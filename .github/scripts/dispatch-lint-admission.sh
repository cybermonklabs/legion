#!/usr/bin/env bash
# Print the qualifying PR number, if any, and write its repository-relative paths to $2.
# Pass `changed` for files the PR adds or changes, or `added` for new migrations alone.
# All logs go to stderr; an empty stdout tells callers to run the ordinary checks.
set -euo pipefail

mode=$1
files=$2
case "$mode" in
  changed | added) ;;
  *) echo "usage: dispatch-lint-admission.sh (changed|added) <paths-file>" >&2; exit 2 ;;
esac

log() { printf 'Dispatch lint admission: %s\n' "$*" >&2; }

case "${GITHUB_EVENT_NAME:-}" in
  pull_request)
    pr=$(jq -er '.number' "${GITHUB_EVENT_PATH:-}" 2>/dev/null) || pr=
    ;;
  merge_group)
    ref=${GITHUB_REF:-}
    if [[ "$ref" =~ ^(refs/heads/)?gh-readonly-queue/main/pr-([1-9][0-9]*)-[0-9a-f]+$ ]]; then
      pr=${BASH_REMATCH[2]}
    else
      pr=
    fi
    ;;
  *) pr= ;;
esac
if ! [[ "$pr" =~ ^[1-9][0-9]*$ ]]; then
  log 'cannot read a pull request number; admitting nothing.'
  exit 0
fi

# The pull request's created_at is read and logged before the cutoff, so each run shows the real
# GitHub read, its permissions included, also while main holds no rules registry yet.
api="repos/${GITHUB_REPOSITORY:-}/pulls/$pr"
if ! created=$(gh api "$api" --jq .created_at) ||
   ! created_seconds=$(jq -ner --arg date "$created" '$date | fromdateiso8601'); then
  log "PR #$pr: cannot read created_at; admitting nothing."
  exit 0
fi
log "PR #$pr created_at: $created."

main=refs/remotes/origin/main
args=(--no-tags --filter=blob:none)
if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
  args+=(--unshallow)
fi

# Git treats a shallow boundary as a root during traversal; its raw commit still names its parents.
if ! timeout -k 5 60 git fetch "${args[@]}" origin "+refs/heads/main:$main" >&2 ||
   ! main_root=$(git rev-list --first-parent --max-parents=0 "$main") ||
   ! root_parents=$(git cat-file commit "$main_root" | sed -n '/^$/,$d; /^parent /p') ||
   [[ -n "$root_parents" ]] ||
   ! cutoff=$(git log --first-parent --full-history --diff-merges=first-parent --diff-filter=A --no-patch \
     --format='%ct %cI' "$main" -- packages/envoy/sqlcheck/rules.go | tail -n 1); then
  log 'cannot read the cutoff from main history; admitting nothing.'
  exit 0
fi
if [[ -z "$cutoff" ]]; then
  log 'no cutoff exists in main history; admitting nothing.'
  exit 0
fi
log "main cutoff: ${cutoff#* }."

if (( created_seconds >= ${cutoff%% *} )); then
  log "PR #$pr did not open before the cutoff; admitting nothing."
  exit 0
fi

# GitHub's file list is capped at 3,000. At the cap we cannot prove we saw the whole diff.
if ! gh api --paginate --slurp "$api/files?per_page=100" |
  jq -er --arg mode "$mode" '
    if length == 0 or any(.[]; type != "array") then error("missing pull request file pages") else add end
    | if length >= 3000 then error("pull request file list reached the GitHub cap") else . end
    | if any(.[]; (.status | type) != "string" or (.filename | type) != "string") then error("malformed pull request file entry") else . end
    | map(select(.status == "added" or ($mode == "changed" and (.status == "modified" or .status == "renamed" or .status == "copied" or .status == "changed"))) | .filename)
    | if any(.[]; test("[\u0000\r\n]")) then error("pull request file names must fit on one line") else join("\n") end
  ' > "$files"; then
  log "PR #$pr: cannot read changed files; admitting nothing."
  exit 0
fi
printf '%s\n' "$pr"
