#!/usr/bin/env bash
# Fails a pull request, or a merge group, that would land a conflict with a pull request labelled
# `priority`: a priority pull request merges first, and no other change makes it resolve a
# conflict it did not make. `.github/workflows/ci.yaml#priority-conflicts` job runs this script on
# every pull request and every merge group, and ci-ok needs that job, so its failure keeps the
# change out of main
# (.github/ci-notes/ci.md#why-a-change-that-conflicts-with-a-priority-pull-request-fails says why
# it is a check of its own and what it costs).
#
# Which change a run is:
#   * pull_request: the pull request the payload names. The run's commit, GITHUB_SHA, is GitHub's
#     test merge of the pull request into its base branch, whose first parent is the base it was
#     made on. The change is judged as the queue will land it: one commit of the test merge's tree
#     on that base, the squash main's queue makes, so a pull request that a priority pull request
#     is stacked on gets the verdict its merge group will get (the test merge keeps the change's
#     own commits, which a stacked priority pull request shares, and the squash does not). A
#     commit that is no merge is refused.
#   * merge_group: the commits from main's commit under the group to GITHUB_SHA, the group's head,
#     which .github/scripts/merge-group-entries.sh lists, oldest first, each with the pull request
#     its subject names, in the repository fetched below. Main's queue squashes each pull request
#     into one commit whose subject ends with ` (#<number>)`, and builds each group on the group in
#     front of it, so the range holds the group's own pull request and every entry ahead of it that
#     has not merged yet: the queue lands those with this group when this group passes, so each is
#     checked here (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). That script
#     refuses a commit whose subject names no pull request, and a range that does not hold the
#     pull request the group's branch (merge_group.head_ref) names, and the check fails on either.
#   * the merge queue's replacement run of a group, a workflow_dispatch on that group's queue
#     branch whose step sets REPLACES_RUN, MERGE_GROUP_BASE and MERGE_GROUP_EVENT_BASE from the
#     outputs of the replacement ci-replacement.sh accepted: judged as that merge group, never as
#     a dispatch that lands nothing. Its queue branch is GITHUB_REF, its head GITHUB_SHA, and its
#     range starts at MERGE_GROUP_BASE, main's commit under the group as the group's own run
#     recorded it, which edited-migrations-base.sh prints for merge-group-entries.sh in place of
#     finding it again, since main moves between the group's run and its replacement. The group's
#     own entry, the commits from its event base MERGE_GROUP_EVENT_BASE (the head of the group
#     ahead) to its head, must lie on that range and hold the pull request the branch names, or
#     the identity is not this group's and the check fails. A replacement whose run or bases are
#     no run id and no commits fails before any read.
#   * any other event, another dispatched run: nothing lands from it, so it passes and reads
#     nothing.
#
# What it is checked against: every open pull request labelled `priority` that is approved
# (reviewDecision APPROVED) or in the merge queue, read through GitHub's GraphQL API, whose budget
# is apart from the REST one the rest of CI spends, a page of 100 at a time until the last. A
# change whose every pull request carries the label passes. Each of the change's own pull requests
# is passed over: in a merge group that is every pull request whose commit the range holds, a
# priority one that is an entry ahead among them, since it lands with the group. Priority pull
# requests are not held to each other, so a conflict that only such a priority entry's own commit
# adds is not counted against the group either (the loop over the candidates, at the end of this
# script, which leaves the priority pull requests out of the culprits `blame` names).
#
# What counts as the change's conflict with one of them, P, in up to four git merge-tree runs,
# between refs named `change`, `priority` and `landed`, so git labels the conflicts of any two of
# them alike (`judge`, below):
#   1. The merge of the change's commit with P's head. Clean: no conflict.
#   2. The same merge of the change's base. Clean: every conflict of step 1 is the change's.
#   3. Otherwise P has fallen behind the base and conflicts with it already, as on 2026-11-26 the
#      one approved, #4156, did with main in 304 files. Every change built on the base carries those
#      into step 1, and they are P's to resolve when it merges the base, whatever lands next. So
#      the change's own edits are applied to step 2's result, over the base (`--merge-base=<base>
#      <change's commit> <a commit of step 2's tree>`): that is what step 1 gives when the change
#      adds no conflict. The change adds none where git applies them cleanly and the result is step
#      1's, the labels of conflict markers aside; otherwise each file git names, or whose result
#      differs from step 1's, is the change's conflict: its edits reach something P changes,
#      inside one of P's conflicts with the base, beside one, at text the base and P each added
#      alike, or anywhere else. Where P renamed a file it conflicts in, step 2's copy carries
#      conflict markers, and below git's 50% likeness git takes the rename for a delete and an
#      add; so where step 3 does not pass, it runs once more with renames found at 1% likeness
#      (`-X find-renames=1%`). That second run can only pass where its result is step 1's own, so a
#      looser pairing of files cannot hide a conflict step 1 has; where it fails too, the files the
#      first run named are reported, since a looser pairing can match files that merely share a
#      line. A conflict git writes no markers
#      for (a binary file's, modify/delete, file/directory, by git's own messages) is the change's
#      too where step 1 lists other stages for it, each with its mode and blob, than step 2 lists
#      for the same path and for the file the change renamed it from, where it did.
# A conflict the change adds fails the check, naming P and the files; where git names no file, it
# fails all the same. The remedy names the pull requests that must merge main and resolve the
# conflict. On a merge group of several pull requests, `blame` (below) judges each commit of the
# range by the same steps, on the commit before it, and the remedy names each whose own commit
# adds the conflict but the priority ones; where only priority ones add it, the conflict is not
# counted, and where no one commit adds it alone, the remedy names every pull request of the group
# but the priority ones. Every path is merged, so file/directory, rename and delete conflicts count
# as content ones do. Where P is stale, step 3 errs toward failing in one known case, and the remedy
# is the same as for a real conflict, to wait for P: a change that resolves one of P's conflicts
# with the base by taking P's text (git cannot apply that edit to the conflict markers). A path
# that really ends with `~change`, `~priority` or `~landed` is reported without that end.
#
# What it fetches, from this public repository and with no credential, into a repository of its
# own: in one fetch, the change's commit and the head of each priority pull request left after the
# label read, with every commit and tree of their history and no file contents
# (--filter=blob:none). A merge base needs the history, at whatever depth it lies below a head that
# has not merged main for weeks, so that fetch is not shallow; git merge-tree fetches the contents
# of the files it merges as it needs them. Main's whole history read that way was 16 MB and took
# 1.8 s from a development machine, and the job log prints the seconds the fetch and each pull
# request's merges took. On a merge group, merge-group-entries.sh then runs
# edited-migrations-base.sh in that repository, whose fetch of main's tip finds the range's base. A
# run where no priority pull request but the one its event names is approved or queued fetches
# nothing.
#
# A read it could not make fails the check rather than pass it, saying what it could not read: a
# label read GitHub refused at every attempt gh-read.sh's gh_read made, an answer that is not the
# shape asked for, a fetch of the heads refused at every attempt, a range merge-group-entries.sh
# could not read (the base script's fetch of main gets one attempt, within the bound
# `.github/scripts/merge-group-entries.sh#base_seconds` sets) or refused, a merge git could not run
# or whose answer could not be read.
#
# Its inputs, from the step's env:
#   GITHUB_EVENT_NAME, GITHUB_EVENT_PATH  the event and the payload Actions wrote for it.
#   GITHUB_SHA         the run's commit: a pull request's test merge, or a merge group's head.
#   GITHUB_REF, REPLACES_RUN, MERGE_GROUP_BASE, MERGE_GROUP_EVENT_BASE  on the merge queue's
#                      replacement run alone: its queue branch, the run it replaces, and the
#                      group's recorded base and event base (ci-replacement.sh's outputs
#                      replaces_run, base_sha and event_base_sha), which merge-group-entries.sh and
#                      edited-migrations-base.sh read from this environment too; REPLACES_RUN is
#                      empty on every other run.
#   GH_TOKEN           the job's github.token, with `pull-requests: read`: the label read, through
#                      gh-read.sh's gh_read, which waits out a spent budget within the job's
#                      JOB_TIMEOUT_MINUTES and tries twice more after any other refusal.
#   GITHUB_REPOSITORY, GITHUB_SERVER_URL  as Actions sets them: the repository read and fetched.
#   RUNNER_TEMP        where the fetch's repository is made.
#
# Every ::error:: line goes to stderr, every other line to stdout. A pull request's title is
# written in an ::error:: line alone, escaped, and every other line names a pull request by its
# number, so no title can start a line of the log.
#
# Run from anywhere: .github/scripts/priority-conflicts.sh
# Its tests are in priority-conflicts.test.sh.
set -euo pipefail
shopt -s inherit_errexit
# sort compares the NUL-separated path lists byte for byte.
export LC_ALL=C
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

# error <text>: one ::error:: line, escaped as a workflow command's data must be, since a title or
# a path can hold a percent sign.
error() {
  local text=$1
  text=${text//'%'/%25}
  text=${text//$'\r'/%0D}
  text=${text//$'\n'/%0A}
  echo "::error::$text" >&2
}

fail() {
  error "$1"
  exit 1
}

event_name=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
# The merge queue's replacement run of a group is judged as that merge group.
replacement=''
if [ "$event_name" = workflow_dispatch ] && [ -n "${REPLACES_RUN:-}" ]; then
  replacement=yes
  event_name=merge_group
fi
if [ "$event_name" != pull_request ] && [ "$event_name" != merge_group ]; then
  echo "A $event_name run lands nothing on a branch, so it cannot land ahead of a priority pull request: nothing to check."
  exit 0
fi
event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the event payload}
head=${GITHUB_SHA:?GITHUB_SHA must name the commit of the run}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
server=${GITHUB_SERVER_URL:?GITHUB_SERVER_URL must name the server the repository is on}
temp=${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the runner}
[[ $head =~ ^[0-9a-f]{40}$ ]] || fail "GITHUB_SHA '$head' is no commit"

# The branch main's queue builds a group on, gh-readonly-queue/<base>/pr-<number>-<parent sha>,
# whose one group names the pull request's number: read from the merge group's head_ref.
queue_branch='gh-readonly-queue/.+/pr-([0-9]+)-[0-9a-f]{40}'

if [ "$event_name" = pull_request ]; then
  number=$(jq -r '.pull_request.number // ""' "$event")
  [[ $number =~ ^[0-9]+$ ]] || fail "the pull_request payload names no pull request number"
  target=$(jq -r '.pull_request.base.ref // ""' "$event")
  change="pull request #$number"
  remedy="merge ${target:-its base branch} into this pull request's branch and resolve the conflict there"
elif [ -n "$replacement" ]; then
  head_ref=${GITHUB_REF:-}
  if ! [[ $head_ref =~ ^refs/heads/${queue_branch}$ ]]; then
    fail "GITHUB_REF '$head_ref' of the replacement of run $REPLACES_RUN names no queued pull request (want refs/heads/gh-readonly-queue/<base>/pr-<number>-<40 hex>)"
  fi
  number=${BASH_REMATCH[1]}
  target=${head_ref#refs/heads/gh-readonly-queue/}
  target=${target%/pr-*}
  change="the merge group of #$number"
  [[ $REPLACES_RUN =~ ^[1-9][0-9]*$ ]] ||
    fail "REPLACES_RUN '$REPLACES_RUN', the merge_group run of $change that this run replaces, is no run id"
  [[ ${MERGE_GROUP_BASE:-} =~ ^[0-9a-f]{40}$ ]] ||
    fail "MERGE_GROUP_BASE '${MERGE_GROUP_BASE:-}', main's commit under $change as run $REPLACES_RUN recorded it, is no commit, so the pull requests the group lands cannot be read without finding that commit again"
  [[ ${MERGE_GROUP_EVENT_BASE:-} =~ ^[0-9a-f]{40}$ ]] ||
    fail "MERGE_GROUP_EVENT_BASE '${MERGE_GROUP_EVENT_BASE:-}', the event base of $change as run $REPLACES_RUN recorded it, is no commit"
else
  head_ref=$(jq -r '.merge_group.head_ref // ""' "$event")
  if ! [[ $head_ref =~ ^(refs/heads/)?${queue_branch}$ ]]; then
    fail "merge_group.head_ref '$head_ref' names no queued pull request (want refs/heads/gh-readonly-queue/<base>/pr-<number>-<40 hex>)"
  fi
  number=${BASH_REMATCH[2]}
  target=$(jq -r '.merge_group.base_ref // "" | ltrimstr("refs/heads/")' "$event")
  change="the merge group of #$number"
  # The remedy names the pull requests whose commits add the conflict (blame, below).
fi
unread="so this check cannot tell whether $change conflicts with a priority pull request, and fails rather than pass unread"

work=$(mktemp -d "$temp/priority-conflicts.XXXXXX")

# The label read, a page at a time: each page's nodes are appended to $work/nodes, one JSON
# object a line. A page that is not the shape asked for, or that says another page follows and
# names no new cursor, fails the check.
read -r -d '' query <<'GRAPHQL' || true
query PriorityPulls($owner: String!, $repo: String!, $after: String) {
  repository(owner: $owner, name: $repo) {
    pullRequests(states: OPEN, labels: ["priority"], first: 100, after: $after) {
      pageInfo { hasNextPage endCursor }
      nodes { number title headRefOid reviewDecision isInMergeQueue }
    }
  }
}
GRAPHQL
shape='.data.repository.pullRequests
  | (.pageInfo.hasNextPage | type == "boolean") and (.nodes | type == "array")
    and all(.nodes[]; (.number | type == "number") and (.title | type == "string")
      and (.headRefOid | type == "string" and test("^[0-9a-f]{40}$"))
      and (.reviewDecision == null or (.reviewDecision | type == "string"))
      and (.isInMergeQueue | type == "boolean"))'
: > "$work/nodes"
after=null
while :; do
  jq -n --arg query "$query" --arg owner "${repository%%/*}" --arg repo "${repository#*/}" \
    --argjson after "$after" \
    '{operationName: "PriorityPulls", query: $query, variables: {owner: $owner, repo: $repo, after: $after}}' \
    > "$work/request.json"
  if ! gh_read gh api graphql --input "$work/request.json" > "$work/answer.json"; then
    fail "GitHub's GraphQL API refused the read of the open pull requests labelled priority at every attempt, $unread"
  fi
  if ! jq -e "$shape" "$work/answer.json" > /dev/null 2>&1; then
    fail "GitHub's GraphQL API answered the read of the open pull requests labelled priority in a shape this check does not read, $unread"
  fi
  jq -c '.data.repository.pullRequests.nodes[]' "$work/answer.json" >> "$work/nodes"
  [ "$(jq -r '.data.repository.pullRequests.pageInfo.hasNextPage' "$work/answer.json")" = true ] || break
  next=$(jq -c '.data.repository.pullRequests.pageInfo.endCursor' "$work/answer.json")
  if [ "$next" = null ] || [ "$next" = "$after" ]; then
    fail "GitHub's GraphQL API said another page of the open pull requests labelled priority follows, and named no new cursor for it, $unread"
  fi
  after=$next
done
# Each priority pull request, once, though a page boundary that moved between two reads lists it
# twice: its number, title and head, and whether it is approved or queued.
pulls=$(jq -s -c 'unique_by(.number)
  | map({number, title, head: .headRefOid,
         landing: (.reviewDecision == "APPROVED" or .isInMergeQueue)})' \
  "$work/nodes")

is_priority() { jq -e --argjson number "$1" 'any(.[]; .number == $number)' <<<"$pulls" > /dev/null; }
title_of() { jq -r --argjson number "$1" 'first(.[] | select(.number == $number) | .title)' <<<"$pulls"; }

if [ "$event_name" = pull_request ] && is_priority "$number"; then
  echo "#$number carries the label priority, and priority pull requests are not held to each other: nothing to check."
  exit 0
fi

list=$(jq -r --argjson number "$number" \
  '.[] | select(.landing and .number != $number) | "\(.number) \(.head)"' <<<"$pulls") ||
  fail "jq could not read the priority pull requests GitHub listed, $unread"
candidates=()
[ -z "$list" ] || mapfile -t candidates <<<"$list"
if [ "${#candidates[@]}" -eq 0 ]; then
  echo "No open pull request labelled priority is approved or in the merge queue but #$number: nothing to check."
  exit 0
fi

# A bare repository whose refs are the three the merges below name, and on a merge group HEAD,
# detached at the group's head, and refs/remotes/origin/main, which edited-migrations-base.sh
# fetches: no automatic gc runs in it between the fetches and the merges, and the commits this
# script writes (the squash of a pull request, a priority pull request merged into the base) carry
# an identity of its own.
repo="$work/repo.git"
git init -q --bare "$repo"
git -C "$repo" config gc.auto 0
git -C "$repo" config maintenance.auto false
git -C "$repo" config user.name priority-conflicts
git -C "$repo" config user.email priority-conflicts@localhost
git -C "$repo" remote add origin "$server/$repository.git"
heads=("$head")
for candidate in "${candidates[@]}"; do
  heads+=("${candidate#* }")
done
started=$SECONDS
if ! gh_read git -C "$repo" fetch --quiet --no-tags --filter=blob:none origin "${heads[@]}"; then
  fail "git could not fetch the commit of $change and the heads of the priority pull requests it is checked against from $server/$repository.git, $unread"
fi
echo "Fetched the commit of $change and ${#candidates[@]} priority head(s), with their history and no file contents, in $((SECONDS - started)) s."

own=("$number")
if [ "$event_name" = pull_request ]; then
  if ! git -C "$repo" rev-parse --verify --quiet "$head^2" > /dev/null; then
    fail "GITHUB_SHA $head is no merge commit, so it is not GitHub's test merge of $change into its base, and this check cannot tell what $change changes"
  fi
  base=$(git -C "$repo" rev-parse --verify "$head^1")
  # The change as the queue will land it: the test merge's tree on its base, one commit.
  change_commit=$(git -C "$repo" commit-tree -p "$base" -m "$change, squashed" "$head^{tree}") ||
    fail "git could not write $change as one commit on its base, $unread"
else
  # The group's pull requests, from merge-group-entries.sh run in the fetched repository, whose
  # HEAD it reads as the group's head. What it says goes to stdout when it answers, and to stderr,
  # its ::error:: line among it, when it does not.
  git -C "$repo" update-ref --no-deref HEAD "$head" ||
    fail "git could not point the fetched repository's HEAD at $head, $unread"
  if ! range=$(cd "$repo" && "$script_dir/merge-group-entries.sh" "$number" 2> "$work/entries.log"); then
    cat "$work/entries.log" >&2
    fail "merge-group-entries.sh could not tell which pull requests $change lands (its lines are above), $unread"
  fi
  cat "$work/entries.log"
  # Each commit of the range and the pull request it squashes, as `<sha> <number>`, oldest first.
  mapfile -t entries <<<"$range"
  own=()
  for entry in "${entries[@]}"; do
    own+=("${entry#* }")
  done
  # A replacement's own entry: the commits from the group's recorded event base, the head of the
  # group ahead, to its head, which lie on the range and hold the pull request its branch names.
  if [ -n "$replacement" ]; then
    if ! git -C "$repo" merge-base --is-ancestor "$MERGE_GROUP_BASE" "$MERGE_GROUP_EVENT_BASE" 2> /dev/null ||
      ! git -C "$repo" merge-base --is-ancestor "$MERGE_GROUP_EVENT_BASE" "$head" 2> /dev/null; then
      fail "the event base $MERGE_GROUP_EVENT_BASE of $change does not lie between main's commit under it, $MERGE_GROUP_BASE, and its head $head, so the group that run $REPLACES_RUN recorded is not this one, $unread"
    fi
    own_entry=$(git -C "$repo" log --format=%s "$MERGE_GROUP_EVENT_BASE..$head") ||
      fail "git could not list the commits of $change above its event base $MERGE_GROUP_EVENT_BASE, $unread"
    if [[ $'\n'"$own_entry"$'\n' != *"(#$number)"$'\n'* ]]; then
      fail "no commit of $change above its event base $MERGE_GROUP_EVENT_BASE names #$number, the pull request its branch names, so the group that run $REPLACES_RUN recorded is not this one, $unread"
    fi
  fi
  # Main's commit under the group, the parent of the oldest commit of the range.
  base=$(git -C "$repo" rev-parse --verify "${entries[0]% *}^1") ||
    fail "git could not read the commit before the oldest commit of $change, $unread"
  change_commit=$head
  every=yes
  for pull in "${own[@]}"; do
    is_priority "$pull" || every=no
  done
  if [ "$every" = yes ]; then
    echo "Every pull request of $change (${own[*]/#/#}) carries the label priority, and priority pull requests are not held to each other: nothing to check."
    exit 0
  fi
fi

# unaside: the NUL-separated paths on stdin, each without the `~change`, `~priority` or `~landed`
# git adds to a path it moves aside under the refs the merges below name, once each.
unaside() { sed -z -E 's/~(change|priority|landed)$//' | sort -z -u; }

names() {
  local paths=() joined
  mapfile -d '' -t paths < <(unaside < "$1")
  joined=$(printf '%s, ' "${paths[@]}")
  echo "${joined%, }"
}

# merge <out> <argument>...: `git merge-tree --write-tree -z`, with its conflicted file info in
# full. Each argument that starts with `-` is an option of git merge-tree; each `<name>=<commit>`
# points refs/heads/<name> at <commit> and merges it by that name, so git labels the conflicts it
# writes with the name. Writes <out>.tree, the tree of the result (a line); <out>.entries, each
# entry of the conflicted file info as `<path>\037<stage> <mode> <oid>`; <out>.paths, every path
# that info and the CONFLICT messages name, once; and <out>.marked, the paths git wrote conflict
# markers into (those of its `CONFLICT (contents)` messages but its `CONFLICT (binary)` ones, as
# git names a binary file's conflict under both); NUL-separated and sorted. Returns 0 for a clean
# merge, 1 for a conflicted one and 2 when git could not merge or its answer could not be read,
# with git's words on stderr. It is called where `set -e` does not reach inside it, so every step
# returns 2 on its own failure.
merge() {
  local out=$1 status=0 argument arguments=() fields=() i count kind
  local entry_shape=$'^([0-7]+) ([0-9a-f]{40}) ([123])\t(.*)$'
  shift
  for argument in "$@"; do
    case $argument in
      -*) arguments+=("$argument") ;;
      ?*=?*)
        git -C "$repo" update-ref "refs/heads/${argument%%=*}" "${argument#*=}" || return 2
        arguments+=("${argument%%=*}")
        ;;
      *) return 2 ;;
    esac
  done
  git -C "$repo" merge-tree --write-tree -z "${arguments[@]}" > "$out" 2> "$out.err" || status=$?
  mapfile -d '' -t fields < "$out" || return 2
  # git answers 1 for a revision it cannot read too, so a merge counts only when its first field
  # is a tree.
  if [ "$status" -gt 1 ] || ! [[ ${fields[0]:-} =~ ^[0-9a-f]{40}$ ]]; then
    cat "$out.err" >&2
    return 2
  fi
  printf '%s\n' "${fields[0]}" > "$out.tree" || return 2
  : > "$out.entries" && : > "$out.paths" && : > "$out.marked" && : > "$out.raw" &&
    : > "$out.text" && : > "$out.binary" || return 2
  [ "$status" -eq 1 ] || return 0
  for ((i = 1; i < ${#fields[@]} && ${#fields[i]} > 0; i++)); do
    [[ ${fields[i]} =~ $entry_shape ]] || return 2
    printf '%s\037%s %s %s\0' "${BASH_REMATCH[4]}" "${BASH_REMATCH[3]}" "${BASH_REMATCH[1]}" \
      "${BASH_REMATCH[2]}" >> "$out.entries" || return 2
    printf '%s\0' "${BASH_REMATCH[4]}" >> "$out.raw" || return 2
  done
  for ((i++; i < ${#fields[@]}; i += count + 3)); do
    count=${fields[i]}
    [[ $count =~ ^[0-9]+$ ]] || return 2
    kind=${fields[i + count + 1]:-}
    [[ $kind == CONFLICT* ]] && [ "$count" -gt 0 ] || continue
    printf '%s\0' "${fields[@]:i+1:count}" >> "$out.raw" || return 2
    case $kind in
      "CONFLICT (contents)") printf '%s\0' "${fields[@]:i+1:count}" >> "$out.text" ;;
      "CONFLICT (binary)") printf '%s\0' "${fields[@]:i+1:count}" >> "$out.binary" ;;
    esac || return 2
  done
  sort -z -o "$out.entries" "$out.entries" && sort -z -u "$out.raw" > "$out.paths" &&
    sort -z -u -o "$out.binary" "$out.binary" &&
    sort -z -u "$out.text" | comm -z -23 - "$out.binary" > "$out.marked" || return 2
  return 1
}

entries_of() {
  local entry
  while IFS= read -r -d '' entry; do
    [ "${entry%%$'\037'*}" != "$2" ] || echo "${entry#*$'\037'}"
  done < "$1"
}

listed() {
  local found=0
  grep -qzxF -- "$2" "$1" || found=$?
  [ "$found" -le 1 ] || fail "could not read $1, $unread"
  return "$found"
}

# unlabelled <tree> <path>: the file at <path> in <tree> with the label taken off each conflict
# marker line, which names a ref or a path and differs between merges that hold the same conflict;
# nothing for a path that is no file in <tree>. Fails when git cannot read the tree or the file.
unlabelled() {
  local entry
  entry=$(git -C "$repo" --literal-pathspecs ls-tree "$1" -- "$2") || return 1
  [[ $entry == *" blob "* ]] || return 0
  git -C "$repo" cat-file blob "$1:$2" | sed -E 's/^(<<<<<<<|>>>>>>>|[|]{7}) .*$/\1/'
}

# The change's own renames, so that a conflict with no markers at a path the change renamed is
# compared with the same file's stages in the base's merge.
declare -A renamed_from=()
renames_read=''
read_renames() {
  local fields=() i
  git -C "$repo" diff --find-renames --name-status -z "$base" "$change_commit" > "$work/renames" ||
    fail "git could not list the renames of $change, $unread"
  mapfile -d '' -t fields < "$work/renames"
  for ((i = 0; i < ${#fields[@]}; )); do
    if [[ ${fields[i]} == R* ]]; then
      renamed_from[${fields[i + 2]}]=${fields[i + 1]}
      i=$((i + 3))
    elif [[ ${fields[i]} == C* ]]; then
      i=$((i + 3))
    else
      i=$((i + 2))
    fi
  done
  renames_read=yes
}

# compare <number>: after a clean step 3 for priority pull request <number>, the paths of the
# change's conflicts into $work/caused: each file where the change's own merge ($work/ours) differs
# from its edits applied to the priority pull request merged into the base ($work/applied), the
# labels of conflict markers aside; and each conflict git writes no markers for (a binary file's,
# modify/delete, file/directory: which ones, git's own messages say, never the file's text) whose
# stages, each with its mode and blob, differ from those the base's merge ($work/before) lists for
# the same path and for the file the change renamed it from.
compare() {
  local pull=$1 path same stages
  : > "$work/caused"
  git -C "$repo" diff --no-renames --name-only -z "$(cat "$work/applied.tree")" "$(cat "$work/ours.tree")" \
    > "$work/differ" || fail "git could not compare the merges of $change with #$pull, $unread"
  while IFS= read -r -d '' path; do
    unlabelled "$(cat "$work/applied.tree")" "$path" > "$work/a" &&
      unlabelled "$(cat "$work/ours.tree")" "$path" > "$work/b" ||
      fail "git could not read $path of the merges of $change with #$pull, $unread"
    same=0
    cmp -s "$work/a" "$work/b" || same=$?
    case $same in
      0) ;;
      1) printf '%s\0' "$path" >> "$work/caused" ;;
      *) fail "could not compare $path of the merges of $change with #$pull, $unread" ;;
    esac
  done < "$work/differ"
  [ -n "$renames_read" ] || read_renames
  while IFS= read -r -d '' path; do
    ! listed "$work/ours.marked" "$path" || continue
    stages=$(entries_of "$work/ours.entries" "$path")
    [ "$stages" != "$(entries_of "$work/before.entries" "$path")" ] || continue
    [ "$stages" != "$(entries_of "$work/before.entries" "${renamed_from[$path]:-$path}")" ] || continue
    printf '%s\0' "$path" >> "$work/caused"
  done < "$work/ours.paths"
}

# judge <number> <head>: whether the change adds a conflict to priority pull request <number> at
# <head>, by the three steps of the header. Sets `verdict` to `clean` or `conflict`, and on a
# conflict leaves in $work/caused the paths git names for it (where step 3 runs, those of its first
# try), NUL-separated, none where git names none. Fails the check where git cannot answer. Called
# bare, never as a condition, so `set -e` holds inside it.
judge() {
  local pull=$1 pull_head=$2 status landed attempt options=() stale
  verdict=clean
  : > "$work/caused"
  status=0
  merge "$work/ours" change="$change_commit" priority="$pull_head" || status=$?
  [ "$status" -le 1 ] || fail "git could not merge $change with #$pull, $unread"
  [ "$status" -eq 1 ] || return 0
  verdict=conflict
  status=0
  merge "$work/before" change="$base" priority="$pull_head" || status=$?
  [ "$status" -le 1 ] || fail "git could not merge the base $base of $change with #$pull, $unread"
  if [ "$status" -eq 0 ]; then
    cp "$work/ours.paths" "$work/caused"
    return 0
  fi
  stale=$(unaside < "$work/before.paths" | tr -cd '\0' | wc -c)
  echo "#$pull already conflicts with the base of $change in $stale file(s): those are its own to resolve, and count against $change only where $change adds a conflict."
  # 3. The change's own edits applied to step 2's result, over the base; where that does not pass,
  # once more with renames found at 1% likeness. The second try can only clear the verdict: a
  # looser pairing can match files that merely share a line, so where it fails too, the paths of
  # the first try name the conflict.
  landed=$(git -C "$repo" commit-tree -p "$base" -m "#$pull merged into $base" "$(cat "$work/before.tree")") ||
    fail "git could not write a commit of #$pull merged into the base of $change, $unread"
  for attempt in default loose; do
    options=(--merge-base="$base")
    [ "$attempt" = default ] || options+=(--strategy-option=find-renames=1%)
    status=0
    merge "$work/applied" "${options[@]}" change="$change_commit" landed="$landed" || status=$?
    case $status in
      0) compare "$pull" ;;
      1) cp "$work/applied.paths" "$work/caused" ;;
      *) fail "git could not apply the edits of $change to #$pull merged into its base, $unread" ;;
    esac
    if [ "$status" -eq 0 ] && ! [ -s "$work/caused" ]; then
      verdict=clean
      return 0
    fi
    [ "$attempt" = loose ] || cp "$work/caused" "$work/caused.first"
  done
  cp "$work/caused.first" "$work/caused"
}

# blame <number> <head>: on a merge group of several pull requests, the pull requests whose own
# commit adds the conflict with priority pull request <number> at <head>, each commit judged as
# `judge` judges the change, on the commit before it in the range, oldest first. Sets `culprits`,
# empty where no one commit adds it alone, and leaves the group's own base, commit and renames as
# they were. It runs after the group's files are read out of $work/caused, which its judgments
# overwrite.
blame() {
  local pull=$1 pull_head=$2 entry sha entry_pull
  local group_base=$base group_commit=$change_commit group_change=$change
  culprits=()
  for entry in "${entries[@]}"; do
    sha=${entry% *}
    entry_pull=${entry#* }
    base=$(git -C "$repo" rev-parse --verify "$sha^1") ||
      fail "git could not read the commit before $sha in $group_change, $unread"
    change_commit=$sha
    change="the commit of #$entry_pull"
    renamed_from=()
    renames_read=''
    judge "$pull" "$pull_head"
    [ "$verdict" = clean ] || culprits+=("$entry_pull")
  done
  base=$group_base
  change_commit=$group_commit
  change=$group_change
  renamed_from=()
  renames_read=''
}

# listed_pulls <number>...: the numbers as `#a`, `#a and #b` or `#a, #b and #c`.
listed_pulls() {
  local text="#$1"
  shift
  while [ $# -gt 1 ]; do
    text+=", #$1"
    shift
  done
  [ $# -eq 0 ] || text+=" and #$1"
  echo "$text"
}

checked=0
conflicts=0
for candidate in "${candidates[@]}"; do
  pull=${candidate%% *}
  pull_head=${candidate#* }
  if [[ " ${own[*]} " == *" $pull "* ]]; then
    echo "#$pull is a pull request of $change itself."
    continue
  fi
  checked=$((checked + 1))
  started=$SECONDS
  judge "$pull" "$pull_head"
  if [ "$verdict" = clean ]; then
    echo "#$pull: no conflict with $change ($((SECONDS - started)) s)."
    continue
  fi
  if [ -s "$work/caused" ]; then
    where="in $(names "$work/caused")"
  else
    where="in a conflict git names no file for"
  fi
  through=''
  if [ "$event_name" = merge_group ]; then
    culprits=("$number")
    if [ "${#entries[@]}" -gt 1 ]; then
      blame "$pull" "$pull_head"
      if [ "${#culprits[@]}" -eq 0 ]; then
        # No one commit adds it alone: every pull request of the group shares it.
        through=", which no one commit of its pull requests adds alone"
        culprits=("${own[@]}")
      fi
      # Priority pull requests are not held to each other: the remedy names none of them, and a
      # conflict only priority ones add is not counted against the group.
      kept=()
      exempt=()
      for culprit in "${culprits[@]}"; do
        if is_priority "$culprit"; then
          exempt+=("$culprit")
        else
          kept+=("$culprit")
        fi
      done
      if [ "${#kept[@]}" -eq 0 ]; then
        echo "#$pull: a conflict with $change that only the commits of priority pull requests add ($(listed_pulls "${exempt[@]}")), and priority pull requests are not held to each other: not counted ($((SECONDS - started)) s)."
        continue
      fi
      culprits=("${kept[@]}")
    fi
    them=$(listed_pulls "${culprits[@]}")
    if [ "${#culprits[@]}" -eq 1 ]; then
      [ -n "$through" ] || [ "${culprits[0]}" = "$number" ] || through=", through the commit of $them"
      remedy="merge ${target:-its base branch} into $them's branch, resolve the conflict and queue $them again"
    else
      [ -n "$through" ] || through=", through the commits of $them"
      remedy="merge ${target:-its base branch} into the branch of each of $them, resolve the conflict and queue each again"
    fi
  fi
  conflicts=$((conflicts + 1))
  echo "#$pull: a conflict with $change ($((SECONDS - started)) s)."
  error "$change conflicts with priority pull request #$pull ($(title_of "$pull")) $where$through. A priority pull request merges first: wait for #$pull to merge, then $remedy."
done

[ "$conflicts" -eq 0 ] || exit 1
echo "$change lands no conflict on an approved or queued priority pull request: $checked checked."
