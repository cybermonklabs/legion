#!/usr/bin/env bash
set -euo pipefail
# shellcheck source=.github/scripts/gh-read.sh
source "$(dirname "$0")/gh-read.sh"

mode=${1:-}
family=${2:-}
case "$mode:$family" in
  commit:?* | hash:?* | build:) ;;
  *)
    echo "::error::usage: cache-superseded.sh commit|hash <family>, or cache-superseded.sh build" >&2
    exit 2
    ;;
esac
: "${REF:?REF must name the ref whose new entry is kept}"
: "${KEEP:?KEEP must name the key the fill saved}"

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

# shellcheck disable=SC2016 # $keep, $ref, $kept and $at are jq's variables, not the shell's
INDEXED='(map(.key == $keep and .ref == $ref) | index(true)) as $kept | to_entries[] | .key as $at | .value'

supersede() {
  local entries=$1 label=$2 base=$3 keep=$4
  kept "$entries" "$label" "$keep" || return 0
  jq -r --arg keep "$keep" --arg base "$base" --arg ref "$REF" \
    "$INDEXED"' | select(.ref == $ref and $at > $kept and (.key == $base or (.key | startswith($base + "-")))) | .id' \
    <<<"$entries" | delete "$label" "which the new entry supersedes"
}

case "$mode" in
  commit)
    base=${KEEP%"-${SHA:?SHA must name the commit the fill saved under}"}
    if [ "$base-$SHA" != "$KEEP" ]; then
      echo "::error::the $family key this leg saved does not end in this run's commit, so nothing is deleted"
      exit 1
    fi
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
    shape='^dispatch-(previous|first-rollout)-build-[A-Za-z0-9]+-[A-Za-z0-9]+-'
    shape+='[0-9a-f]{64}-[0-9a-f]{40}$'
    if ! [[ $KEEP =~ $shape ]]; then
      echo "::error::the kept key does not have the shape dispatch-builds gives it, so nothing is deleted"
      exit 1
    fi
    prefix=${KEEP%-*}
    prefix=${prefix%-*}-
    entries=$(gh_wait_reset gh cache list --key "$prefix" --sort created_at --order desc --limit 1000 --json id,key,ref)
    kept "$entries" "$prefix" || exit 0
    remote=${GITHUB_SERVER_URL:-https://github.com}/$GH_REPO.git
    own=false
    if ! head=$(git ls-remote "$remote" refs/heads/main |
      awk -F '\t' '$2 == "refs/heads/main" { print $1 }'); then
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
    keep_commit=${KEEP##*-}
    history=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/cache-superseded.XXXXXX")
    trap 'rm -rf "$history"' EXIT
    fetched=no
    fetch() {
      local status=0 key rc
      git -C "$history" fetch --quiet --no-tags --filter=tree:0 origin "$1" || status=$?
      for key in promisor partialclonefilter; do
        rc=0
        git -C "$history" config --unset-all "remote.origin.$key" || rc=$?
        if [ "$rc" -ne 0 ] && [ "$rc" -ne 5 ]; then
          fetched=failed
          status=$rc
        fi
      done
      return "$status"
    }
    held() { git -C "$history" cat-file -e "$1^{commit}" 2>/dev/null || fetch "$1"; }
    read_order() {
      local rc=0
      order=unread
      if [ "$fetched" = no ]; then
        fetched=failed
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
    jq -r --arg keep "$KEEP" --arg ref "$REF" --arg prefix "$prefix" --arg shape "$shape" \
      --arg keep_commit "$keep_commit" --argjson own "$own" "$INDEXED"'
      | select((.key | startswith($prefix)) and (.ref != $ref or ($own and $at > $kept)))
      | (.id | if type == "number" then tostring else "invalid" end) as $id
      | if .ref == $ref and $id != "invalid" and (.key | (contains("\n") | not) and test($shape))
          and .key[-40:] != $keep_commit
        then "\($id) \(.key[-40:])" else "\($id) -" end' <<<"$entries" |
      while read -r id commit; do
        if [ "$commit" = - ]; then
          echo "$id"
          continue
        fi
        read_order "$commit" </dev/null >&2
        case $order in
          behind) echo "$id" ;;
          ahead) echo "Entry $id built a later commit than this run's build, so it is kept" >&2 ;;
          diverged)
            echo "::warning::entry $id built a commit that diverged from this run's build," \
              "so it is kept" >&2
            ;;
          *)
            echo "::warning::entry $id: the order of its build commit and this run's could not" \
              "be read, so it is kept" >&2
            ;;
        esac
      done | delete "$prefix" "which this repository keeps no more"
    ;;
esac
