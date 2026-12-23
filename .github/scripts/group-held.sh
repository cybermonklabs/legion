#!/usr/bin/env bash
set -euo pipefail

withhold=false
case "${1:-}:$#" in
  :0) ;;
  --withhold:1) withhold=true ;;
  *)
    echo "::error::usage: group-held.sh [--withhold]" >&2
    exit 2
    ;;
esac

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
ref=${GITHUB_REF:?GITHUB_REF must name the ref the run is of}
head=${GITHUB_SHA:?GITHUB_SHA must name the run head}
pause=${GROUP_HELD_PAUSE_SECONDS:-10}
case "$event:$ref" in
  merge_group:refs/heads/gh-readonly-queue/* | workflow_dispatch:refs/heads/gh-readonly-queue/* | \
    workflow_dispatch:refs/heads/force-march/*)
    branch=${ref#refs/heads/}
    case $branch in
      gh-readonly-queue/*)
        base=${branch#gh-readonly-queue/}
        base=${base%/pr-*}
        ;;
      *) base=main ;;
    esac
    ;;
  *)
    echo "group-held: this run ($event of $ref) tests no queue group, so there is nothing to check"
    exit 0
    ;;
esac
remote="${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository}.git"

held() {
  echo "group-held: $1, so this run goes on"
  exit 0
}

read_branch() {
  local out status=0 listed tip
  out=$(cd / && timeout 30 git ls-remote "$remote" HEAD "refs/heads/$branch" 2>&1) || status=$?
  if [ "$status" != 0 ]; then
    echo "::warning::group-held: the $1 read of $remote failed (exit $status): $(tail -n 1 <<<"$out")" >&2
    return 1
  fi
  listed=$(awk '$2 == "HEAD" { print $1 }' <<<"$out")
  if [ -z "$listed" ]; then
    echo "::warning::group-held: UNKNOWN: the $1 read of $remote listed no HEAD, so it saw nothing" >&2
    return 1
  fi
  tip=$(awk -v ref="refs/heads/$branch" '$2 == ref { print $1 }' <<<"$out")
  echo "${tip:-absent}"
}

shown() { if [ "$1" = absent ]; then echo "absent"; else echo "at $1"; fi; }

contains() {
  local dir out status=0
  dir=$(mktemp -d)
  out=$(cd / && timeout 120 git clone -q --bare --filter=tree:0 --single-branch --branch "$base" --no-tags \
    "$remote" "$dir/history.git" 2>&1 && git -C "$dir/history.git" remote remove origin 2>&1) || status=$?
  if [ "$status" != 0 ]; then
    rm -rf "$dir"
    echo "::warning::group-held: the read of $base's history from $remote failed (exit $status): $(tail -n 1 <<<"$out")" >&2
    return 1
  fi
  if ! git -C "$dir/history.git" cat-file -e "$head" 2>/dev/null; then
    rm -rf "$dir"
    echo no
    return 0
  fi
  git -C "$dir/history.git" merge-base --is-ancestor "$head" "refs/heads/$base" || status=$?
  rm -rf "$dir"
  case $status in
    0) echo yes ;;
    1) echo no ;;
    *)
      echo "::warning::group-held: UNKNOWN: git merge-base --is-ancestor of $head and $base exited $status, so it saw nothing" >&2
      return 1
      ;;
  esac
}

observed() {
  local what=$1 tries=${GROUP_HELD_VERDICT_READS:-4} try=1 answer
  shift
  until answer=$("$@"); do
    if [ "$try" -ge "$tries" ]; then
      echo "::error::group-held: UNKNOWN: $try tries of $what, $pause s apart, saw nothing, so ci-ok posts no verdict for a group it cannot show the queue still holds" >&2
      exit 1
    fi
    try=$((try + 1))
    sleep "$pause"
  done
  echo "$answer"
}

if [ "$withhold" = true ]; then
  first=$(observed "the first read of $branch" read_branch first)
else
  first=$(read_branch first) || held "the first read of $branch saw nothing"
fi
[ "$first" != "$head" ] || held "$branch is at this run's head $head"
sleep "$pause"
if [ "$withhold" = true ]; then
  second=$(observed "the second read of $branch" read_branch second)
else
  second=$(read_branch second) || held "the second read of $branch saw nothing"
fi
[ "$second" != "$head" ] || held "$branch is at this run's head $head again at the second read"

if [ "$withhold" = true ]; then
  merged=$(observed "the read of $base's history" contains)
else
  merged=$(contains) || held "the read of $base's history saw nothing"
fi
[ "$merged" != yes ] || held "$branch is gone and $base holds this run's head $head: the group merged"

what="the merge queue no longer holds this run's group: $branch was $(shown "$first"), and $pause s later $(shown "$second"), where this run's head is $head"
if [ "$withhold" = false ]; then
  echo "::error::$what. This job starts no more work for it; what the run's legs finished is in the remote cache."
  exit 1
fi

echo "group-held: $what. ci-ok withholds the verdict: it force-cancels this run, every other job of which has ended, so its check run concludes cancelled, with no verdict."
if ! gh api --silent --method POST "repos/$GITHUB_REPOSITORY/actions/runs/${GITHUB_RUN_ID:?GITHUB_RUN_ID must name this run}/force-cancel"; then
  echo "::error::group-held: GitHub refused the force-cancel of run $GITHUB_RUN_ID, so ci-ok fails rather than judge a group the queue no longer holds" >&2
  exit 1
fi
sleep "${GROUP_HELD_WAIT_SECONDS:-300}"
echo "::error::group-held: run $GITHUB_RUN_ID still runs ${GROUP_HELD_WAIT_SECONDS:-300} s after GitHub accepted its force-cancel, so ci-ok fails rather than judge a group the queue no longer holds" >&2
exit 1
