#!/usr/bin/env bash
# cache-superseded.sh <mode> [<family>]: deletes the Actions cache entries a newer save superseded,
# keeping the one it names: a fill of .github/workflows/ci-caches.yaml,
# or codeql.yaml's save of the Go module cache. The fills' *-superseded jobs and codeql.yaml's
# gomod-superseded run it, each in a job of its own so the token that may delete caches is in no
# job that builds or analyses code
# (.github/ci-notes/ci-caches.md#what-the-refill-superseded-job-deletes-and-why-it-is-a-job-of-its-own).
#
#   commit <family>        refill-superseded and bazel-superseded: KEEP is the key a fill saved,
#                          the readers' key followed by `-$SHA`. Deletes every entry of REF created
#                          before KEEP's whose key is the readers' key or starts with it and a `-`.
#                          ci-caches.yaml's fills run one at a time, so no entry is newer and every
#                          other one goes. <family> names the entries in the messages alone.
#   hash <family>          envoy-infra-superseded, prepush-strace-superseded and codeql.yaml's
#                          gomod-superseded: KEEP is a key holding one 64-hex inputs hash (module
#                          files, or the strace recipe), and no other part of the key may be 64 hex
#                          digits. Deletes every other entry of REF of the family whose key is KEEP
#                          but for that hash, whatever its age: the same runner, Go or platform,
#                          other inputs, the hashless key included.
#   build                  dispatch-builds-superseded: KEEP is a Dispatch build's key, the build,
#                          the runner's OS and architecture, the script's 64-hex hash and the
#                          40-hex commit it built. With main's head read as a commit, deletes
#                          every entry of that build, OS and architecture on any other ref,
#                          whatever its age. Where that head is SHA, it also deletes REF's entries
#                          created before KEEP's whose build commit is KEEP's, an ancestor of
#                          KEEP's, or unreadable from the key, and keeps a later or diverged
#                          commit's and one whose order cannot be read, since two runs at one head
#                          can build two releases. ROLLBACK_KEEP retains the fixed rollback
#                          entry on REF across normal previous-release cache pruning. Main's head
#                          and the order of two build commits come from git, not GitHub's API:
#                          `git ls-remote` reads the head, and `git merge-base --is-ancestor` the
#                          order, over main's commits without their trees, fetched into a bare
#                          repository of the run's own when the first entry needs an order. A
#                          commit main's history lacks is fetched by its SHA; one git cannot
#                          fetch or order leaves the entry kept.
#
# Its environment: KEEP; REF, the ref whose new entry is kept (github.ref), whose entries alone the
# commit and hash modes read, where build mode reads every ref's; SHA (commit and build modes,
# github.sha); GH_TOKEN and GH_REPO for gh; and for build mode's git, GITHUB_SERVER_URL
# (https://github.com when unset), whose $GH_REPO.git it reads with no credential, the repository
# being public, and RUNNER_TEMP (TMPDIR when unset), where it makes the history repository.
# None is deleted unless KEEP is among REF's entries, so a save that did not land leaves the old
# entries in place. A cache key
# is text any build that saves on a ref chose, so no key is split or printed: the list stays JSON,
# jq selects the ids, one record per line, and in build mode prints nothing of a key beside an
# id but a validated 40-hex build commit; each id is checked to be a number before
# `gh cache delete` gets it, so a key holding a newline cannot add a line of its own, such as
# `--all`, to that list. Each gh call waits out a
# spent API budget within the job's limit (JOB_TIMEOUT_MINUTES) and fails by name past it
# (gh-read.sh). A mode it does not know, or one missing its family, exits 2 naming the usage.
set -euo pipefail
# shellcheck source=.github/scripts/gh-read.sh
source "$(dirname "$0")/gh-read.sh"
# shellcheck source=.github/scripts/ci-log-guard.sh
source "$(dirname "$0")/ci-log-guard.sh"
# shellcheck source=.github/scripts/ci-log-command.sh
source "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh"

mode=${1:-}
family=${2:-}
case "$mode:$family" in
  commit:?* | hash:?* | build:) ;;
  *)
    printf '%s' 'usage: cache-superseded.sh commit|hash <family>, or cache-superseded.sh build' | ci_log_command error || exit "$?"
    exit 2
    ;;
esac
: "${REF:?REF must name the ref whose new entry is kept}"
: "${KEEP:?KEEP must name the key the fill saved}"

# delete <what> <why>: deletes each id read on stdin, refusing one that is not a number.
delete() {
  while read -r id; do
    if ! [[ $id =~ ^[0-9]+$ ]]; then
      printf '%s' 'the cache list gave an id that is not a number, so nothing more is deleted' | ci_log_command error || exit "$?"
      exit 1
    fi
    echo "Deleting $1 entry $id, $2"
    gh_wait_reset gh cache delete "$id" >&2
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
  printf "the new %s entry is not among this ref's entries, so none is deleted" "$2" | ci_log_command warning || exit "$?"
  return 1
}

# A jq program's head that yields each entry of a list GitHub sorted newest first, with $at its
# place in the list and $kept the place of KEEP's entry, so `$at > $kept` holds for the entries
# created before KEEP's.
# shellcheck disable=SC2016 # $keep, $ref, $kept and $at are jq's variables, not the shell's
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
      printf "the %s key this leg saved does not end in this run's commit, so nothing is deleted" "$family" | ci_log_command error || exit "$?"
      exit 1
    fi
    # Newest first, by GitHub's own creation order, so the new entry is among the entries read
    # however many older ones a failed run left behind.
    entries=$(gh_wait_reset gh cache list --ref "$REF" --key "$base" --sort created_at --order desc --limit 100 --json id,key,ref)
    supersede "$entries" "$family" "$base" "$KEEP"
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
    shape='^dispatch-(previous|first-rollout|base|rank-first)-build-[A-Za-z0-9]+-[A-Za-z0-9]+-'
    shape+='[0-9a-f]{64}-[0-9a-f]{40}$'
    if ! [[ $KEEP =~ $shape ]]; then
      printf '%s' 'the kept key does not have the shape dispatch-builds gives it, so nothing is deleted' | ci_log_command error || exit "$?"
      exit 1
    fi
    # The build, OS and architecture: the key without its script hash and commit.
    prefix=${KEEP%-*}
    prefix=${prefix%-*}-
    # Every ref's entries, newest first by GitHub's creation order; gh pages past 100 up to the
    # limit, far above what one build holds.
    entries=$(gh_wait_reset gh cache list --key "$prefix" --sort created_at --order desc --limit 1000 --json id,key,ref)
    kept "$entries" "$prefix" || exit 0
    remote=${GITHUB_SERVER_URL:-https://github.com}/$GH_REPO.git
    # Stale fills can save after a newer release; only the current main identity may prune main.
    own=false
    if ! head=$(ci_log_guard_stderr git ls-remote "$remote" refs/heads/main |
      awk -F '\t' '$2 == "refs/heads/main" { print $1 }'); then
      printf '%s' "main's head could not be read, so no entry is deleted" | ci_log_command warning || exit "$?"
      exit 0
    elif ! [[ $head =~ ^[0-9a-f]{40}$ ]]; then
      printf '%s' "main's head was read as no 40-hex commit, so no entry is deleted" | ci_log_command warning || exit "$?"
      exit 0
    elif [ "$head" != "$SHA" ]; then
      echo "main's head is $head, not this run's commit $SHA, so no entry of $REF is deleted"
    else
      own=true
    fi
    keep_commit=${KEEP##*-}
    history=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/cache-superseded.XXXXXX")
    trap 'rm -rf "$history"' EXIT
    # The history repository's state: no (not made yet), yes (main's history and KEEP's build
    # commit fetched) or failed, which leaves every entry that needs an order kept.
    fetched=no
    # fetch <refspec>: fetches commits without their trees into the history repository. The filter
    # makes origin a promisor remote, from which any read that meets a missing object would fetch
    # it with its whole history and every tree. git writes the two settings that make it one before
    # it fetches, so they are removed after every fetch, failed or not, and such a read is a git
    # error, which keeps the entry. Where they cannot be removed, no later entry is ordered.
    fetch() {
      local status=0 key rc
      ci_log_guard git -C "$history" fetch --quiet --no-tags --filter=tree:0 origin "$1" || status=$?
      for key in promisor partialclonefilter; do
        rc=0
        git -C "$history" config --unset-all "remote.origin.$key" || rc=$?
        # 5: the key is not set, as after a fetch that failed before writing it.
        if [ "$rc" -ne 0 ] && [ "$rc" -ne 5 ]; then
          fetched=failed
          status=$rc
        fi
      done
      return "$status"
    }
    # held <commit>: whether the history repository holds <commit>, fetching it by its SHA, with
    # the history main's lacks, when it does not.
    held() { git -C "$history" cat-file -e "$1^{commit}" 2>/dev/null || fetch "$1"; }
    # read_order <commit>: sets order to where <commit> stands to KEEP's build commit: behind (its
    # ancestor), ahead (its descendant), diverged (neither), or unread when git cannot say.
    read_order() {
      local rc=0
      order=unread
      if [ "$fetched" = no ]; then
        fetched=failed
        # No automatic maintenance: a fetch can start it in the background, writing into the
        # repository after the fetch returns, and a write that overlaps the EXIT trap's removal can
        # make the removal fail, which then replaces the run's exit code.
        if git init --quiet --bare "$history" &&
          git -C "$history" config remote.origin.url "$remote" &&
          git -C "$history" config maintenance.auto false &&
          fetch refs/heads/main:refs/heads/main && held "$keep_commit"; then
          fetched=yes
        fi
      fi
      if [ "$fetched" != yes ] || ! held "$1"; then
        return 0
      fi
      git -C "$history" merge-base --is-ancestor "$1" "$keep_commit" || rc=$?
      if [ "$rc" -eq 0 ]; then
        order=behind
        return 0
      elif [ "$rc" -ne 1 ]; then
        return 0
      fi
      rc=0
      git -C "$history" merge-base --is-ancestor "$keep_commit" "$1" || rc=$?
      case $rc in
        0) order=ahead ;;
        1) order=diverged ;;
      esac
    }
    # jq's `$` also matches before a final newline, so a key of KEEP's shape ending in one would
    # split its record: the newline guard stands beside the anchored test for that reason.
    jq -r --arg keep "$KEEP" --arg ref "$REF" --arg prefix "$prefix" --arg shape "$shape" \
      --arg keep_commit "$keep_commit" --arg rollback_keep "${ROLLBACK_KEEP:-}" --argjson own "$own" "$INDEXED"'
      | select((.key | startswith($prefix)) and (.ref != $ref or ($own and $at > $kept)))
      | select(.ref != $ref or .key != $rollback_keep)
      | (.id | if type == "number" then tostring else "invalid" end) as $id
      | if .ref == $ref and $id != "invalid" and (.key | (contains("\n") | not) and test($shape))
          and .key[-40:] != $keep_commit
        then "\($id) \(.key[-40:])" else "\($id) -" end' <<<"$entries" |
      while read -r id commit; do
        if [ "$commit" = - ]; then
          echo "$id"
          continue
        fi
        # Its output goes to stderr: what reaches stdout here is an id to delete.
        read_order "$commit" </dev/null >&2
        case $order in
          behind) echo "$id" ;;
          ahead) echo "Entry $id built a later commit than this run's build, so it is kept" >&2 ;;
          diverged)
            printf "entry %s built a commit that diverged from this run's build, so it is kept" "$id" |
              ci_log_command warning || exit "$?"
            ;;
          *)
            printf "entry %s: the order of its build commit and this run's could not be read, so it is kept" "$id" |
              ci_log_command warning || exit "$?"
            ;;
        esac
      done | delete "$prefix" "which this repository keeps no more"
    ;;
esac
