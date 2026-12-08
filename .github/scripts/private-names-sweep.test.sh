#!/usr/bin/env bash
# Tests for `private-names-sweep.sh`: of the open pull requests into main, it moves each
# same-repository, ready one that is not in the merge queue, whose head's Actions check suites hold
# no `private-names` check run and that is on no branch a Legion daemon tracks or is approved, to a
# temporary base it makes at main's tip and back to main, sending the base alone, after reading it
# again; it passes over a fork's, a draft's, a queued one, a daemon-tracked one not yet approved,
# one that carries the check and one that changed since the listing; it sets a base back even
# when the change away failed with no refusal, tries a failed return once more, and names a pull
# request it could not set back, keeping the temporary base it still stands on, as it
# does when interrupted between the two changes; after that read and before the first
# change of base it runs the repair helper on the head, with the floor, and
# counts or names its outcome, a deferred one as still running; it lists 10 pull requests a page
# and asks a page again after a resource limit or a server error, up to three tries; --dry-run
# changes nothing; --pull-request limits it to one pull request under the same rules; a listing, a
# page, a cursor, a head or a budget it cannot read is UNKNOWN and changes nothing past it; a
# change GitHub refuses is named while the others go on; it changes no base unless the budget,
# less that change and its restoration, stays at or over a third of the limit or the floor set,
# reading the helper's reported budget too, and a 403 or 429 stops it; it pauses before each
# change; a floor or an option value it cannot use is refused; and a listing of none says 0.
#
# A stand-in `gh` on PATH answers the script's calls from files a case writes: the GraphQL listing
# (`api graphql`, one page a file, `page.<cursor or first>`; each line of `list-failures` is the
# error output of one failed call, in order, before the page is served); the GraphQL read of one
# pull request (`-F number=<n>`: the line of `pr.<n>`, the first of several lines each read, or
# else its node of a page; the error output `fail-read.<n>` holds); main's tip (`git/ref/heads/main`,
# always `main_sha`); the making of a branch (`POST git/refs`, kept as `made`, or failing with the
# error output `fail-create` holds); a change of a pull request's base
# (`PATCH pulls/<n> -f base=<b>`: each call takes the next line of `patch-failures.<n>`, an error
# output to fail with or `-` for none; else it appends the base to `bases.<n>` and answers with the
# head `head-after.<n>` holds, its own by default, and where `interrupt-after-away.<n>` exists a
# change away then sends SIGTERM to its parent, the sweep); and the deletion of a branch
# (`DELETE git/refs/heads/<b>`, kept as `deleted`, or failing with the error output `fail-delete`
# holds). Each REST answer spends one call of the `remaining limit` that `budget` holds,
# `9000 15000` by default, and reports what is left in `X-RateLimit-Remaining` and
# `X-RateLimit-Limit`, except where `budget` holds `none`, or for #<n>'s changes where
# `no-budget.<n>` exists. A stand-in repair helper, passed as --repair-helper (or as `go` on PATH
# for the default command), takes only the one argument vector the sweep owes it, spends
# `repair-calls` calls (2 by default) and prints the outcome `repair.<n>` holds (no-legacy-run by
# default) with the budget left as its `rate`, unless `repair-no-rate` exists; where
# `repair-exit.<n>` exists it prints that and exits 1. A stand-in `sleep` logs the pause. Every
# stand-in refuses a call of any other shape, and logs each call to `calls`.
#
# Run from anywhere: .github/scripts/private-names-sweep.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
sweep="$script_dir/private-names-sweep.sh"
root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh disable=SC1091 # followed under -x; not without it
source "$script_dir/test-lib.sh"

temp=private-names-sweep/base
main_sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa

mkdir -p "$work/bin" "$work/gobin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
dir=$STUB_DIR
all="$*"
printf '%s\n' "${all//$'\n'/ }" >> "$dir/calls"

# next <file>: prints the first line of <file> and drops it; nothing where it is missing or empty.
next() {
  [ -s "$1" ] || return 0
  head -n 1 "$1"
  tail -n +2 "$1" > "$1.rest"
  mv "$1.rest" "$1"
}

# answer <status> <body> [bare]: an answer as `gh api --include` prints it. It spends one call of
# the budget and reports what is left, unless `bare` is given or `budget` holds `none`.
answer() {
  local remaining limit
  printf 'HTTP/2.0 %s\r\nContent-Type: application/json\r\n' "$1"
  if [ "$(cat "$dir/budget" 2> /dev/null)" != none ]; then
    read -r remaining limit < <(cat "$dir/budget" 2> /dev/null || echo 9000 15000)
    remaining=$((remaining - 1))
    echo "$remaining $limit" > "$dir/budget"
    [ "${3:-}" = bare ] || printf 'X-Ratelimit-Limit: %s\r\nX-Ratelimit-Remaining: %s\r\n' "$limit" "$remaining"
  fi
  printf '\r\n%s\n' "$2"
}

if [ "$1 $2" = "api graphql" ]; then
  shift 2
  after=first owner='' repo='' number='' query=''
  while [ $# -gt 0 ]; do
    case $1 in
      -f) case $2 in after=*) after=${2#after=} ;; query=*) query=${2#query=} ;; esac; shift 2 ;;
      -F) case $2 in owner=*) owner=${2#owner=} ;; repo=*) repo=${2#repo=} ;; number=*) number=${2#number=} ;; esac; shift 2 ;;
      *) echo "stub gh: unexpected graphql argument $1" >&2; exit 64 ;;
    esac
  done
  [ "$owner/$repo" = acme/widgets ] || { echo "stub gh: listing of $owner/$repo" >&2; exit 64; }
  if [ -n "$number" ]; then
    printf '%s' "$query" > "$dir/query-one"
    [ ! -e "$dir/fail-read.$number" ] || { cat "$dir/fail-read.$number" >&2; exit 1; }
    if [ -e "$dir/pr.$number" ] && [ "$(wc -l < "$dir/pr.$number")" -gt 1 ]; then
      node=$(next "$dir/pr.$number")
    elif [ -e "$dir/pr.$number" ]; then
      node=$(cat "$dir/pr.$number")
    else
      node=$(cat "$dir"/page.* 2> /dev/null | jq -c --argjson n "$number" '.data.repository.pullRequests.nodes[] | select(.number == $n)' | head -n 1) || node=''
    fi
    [ -n "$node" ] || { echo "gh: Could not resolve to a PullRequest with the number of $number." >&2; exit 1; }
    jq -n --argjson node "$node" '{data: {repository: {pullRequest: $node}}}'
    exit 0
  fi
  printf '%s' "$query" > "$dir/query"
  if [ -s "$dir/list-failures" ]; then
    next "$dir/list-failures" >&2
    exit 1
  fi
  cat "$dir/page.$after"
  exit 0
fi
if [ "$*" = "api --include repos/acme/widgets/git/ref/heads/main" ]; then
  answer '200 OK' "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"$(printf 'a%.0s' {1..40})\", \"type\": \"commit\"}}"
  exit 0
fi
if [ $# -eq 9 ] && [ "$1 $2 $3 $4 $5 $6 $8" = "api --include --method POST repos/acme/widgets/git/refs -f -f" ] &&
  [[ $7 == ref=refs/heads/* && $9 == sha=* ]]; then
  [ ! -e "$dir/fail-create" ] || { cat "$dir/fail-create" >&2; exit 1; }
  echo "${7#ref=refs/heads/} ${9#sha=}" > "$dir/made"
  answer '201 Created' "{\"ref\": \"${7#ref=}\"}"
  exit 0
fi
if [ $# -eq 7 ] && [ "$1 $2 $3 $4 $6" = "api --include --method PATCH -f" ] &&
  [[ $5 =~ ^repos/acme/widgets/pulls/([0-9]+)$ ]] && [[ $7 == base=* ]]; then
  number=${BASH_REMATCH[1]}
  failure=$(next "$dir/patch-failures.$number")
  if [ -n "$failure" ] && [ "$failure" != - ]; then
    echo "$failure" >&2
    exit 1
  fi
  echo "${7#base=}" >> "$dir/bases.$number"
  head=$(cat "$dir/head-after.$number" 2> /dev/null || printf '%040d' "$number")
  answer '200 OK' "$(jq -cn --argjson n "$number" --arg head "$head" --arg base "${7#base=}" \
    '{number: $n, title: "feat: a title", body: "A body.", head: {sha: $head}, base: {ref: $base}}')" \
    "$([ ! -e "$dir/no-budget.$number" ] || echo bare)"
  if [ -e "$dir/interrupt-after-away.$number" ] && [ "${7#base=}" != main ]; then
    kill -TERM "$PPID"
  fi
  exit 0
fi
if [ $# -eq 4 ] && [ "$1 $2 $3" = "api --method DELETE" ] && [[ $4 =~ ^repos/acme/widgets/git/refs/heads/(.+)$ ]]; then
  [ ! -e "$dir/fail-delete" ] || { cat "$dir/fail-delete" >&2; exit 1; }
  echo "${BASH_REMATCH[1]}" > "$dir/deleted"
  exit 0
fi
echo "stub gh: unexpected call: $*" >&2
exit 64
GH

cat > "$work/bin/repair" <<'HELPER'
#!/usr/bin/env bash
set -euo pipefail
dir=$STUB_DIR
if [ "$(basename "$0")" = go ]; then
  printf 'go %s\n' "$*" >> "$dir/calls"
  if ! { [ $# -gt 4 ] && [ "$1 $3 $4" = "-C run ./ci/cmd/pr-title-repair" ]; }; then
    echo "stub go: unexpected call: $*" >&2
    exit 64
  fi
  shift 4
else
  printf 'helper %s\n' "$*" >> "$dir/calls"
fi
if ! { [ $# -eq 11 ] && [ "$1 $2 $3 $4 $5 $7 $9 ${11}" = "edit repair --repo acme/widgets --pull-request --head --keep-calls --apply" ] &&
  [[ $6 =~ ^[0-9]+$ && $8 =~ ^[0-9a-f]{40}$ && ${10} =~ ^[0-9]+$ ]]; }; then
  echo "stub helper: unexpected call: $*" >&2
  exit 64
fi
number=$6
if [ -e "$dir/repair-exit.$number" ]; then
  cat "$dir/repair-exit.$number" >&2
  exit 1
fi
rate=null
if [ "$(cat "$dir/budget" 2> /dev/null)" != none ]; then
  read -r remaining limit < <(cat "$dir/budget" 2> /dev/null || echo 9000 15000)
  remaining=$((remaining - $(cat "$dir/repair-calls" 2> /dev/null || echo 2)))
  echo "$remaining $limit" > "$dir/budget"
  [ -e "$dir/repair-no-rate" ] || rate="{\"remaining\": $remaining, \"limit\": $limit, \"resource\": \"core\"}"
fi
outcome=$(cat "$dir/repair.$number" 2> /dev/null ||
  echo '{"result": "no-legacy-run", "reason": "no .github/workflows/pr-title.yaml pull_request run at the head carries a pr-title row"}')
jq --argjson n "$number" --arg head "$8" --argjson rate "$rate" \
  '{mode: "edit", repository: "acme/widgets", pull_request: $n, head: $head} + . + (if $rate == null then {} else {rate: $rate} end)' <<< "$outcome"
HELPER
cp "$work/bin/repair" "$work/gobin/go"

cat > "$work/bin/sleep" <<'SLEEP'
#!/usr/bin/env bash
printf 'sleep %s\n' "$*" >> "$STUB_DIR/calls"
SLEEP
chmod +x "$work/bin/gh" "$work/bin/repair" "$work/gobin/go" "$work/bin/sleep"

# sha <n>: the 40-digit commit id this harness derives from <n>.
sha() { printf '%040d' "$1"; }

# pr <number> <same|fork> <draft: true|false> <private-names runs on its head> [branch]
# [last commit's sha] [review decision]: one node, on one line, of a listing page or of the read
# of one pull request, its head sha derived from its number. The runs sit in the second of its two
# Actions check suites; it is open into main and not queued, its branch is `topic-<number>`, its
# last commit its head and its review decision none, unless given or changed with jq.
pr() {
  local sha
  sha=$(sha "$1")
  jq -cn --argjson n "$1" --arg sha "$sha" --argjson fork "$([ "$2" = fork ] && echo true || echo false)" \
    --argjson draft "$3" --argjson runs "$4" --arg branch "${5:-topic-$1}" --arg oid "${6:-$sha}" \
    --arg decision "${7:-}" \
    '{number: $n, state: "OPEN", baseRefName: "main", isDraft: $draft, isCrossRepository: $fork,
      isInMergeQueue: false, headRefName: $branch, headRefOid: $sha,
      reviewDecision: (if $decision == "" then null else $decision end),
      commits: {nodes: [{commit: {oid: $oid, checkSuites: {
        nodes: [{checkRuns: {totalCount: 0}}, {checkRuns: {totalCount: $runs}}]}}}]}}'
}

# page <dir> <name> <total> <next cursor or ''> <node...>: one listing page.
page() {
  local dir=$1 name=$2 total=$3 next=$4
  shift 4
  jq -n --argjson total "$total" --arg next "$next" '[$ARGS.positional[] | fromjson] as $nodes |
    {data: {repository: {pullRequests: {totalCount: $total,
      pageInfo: {hasNextPage: ($next != ""), endCursor: (if $next == "" then null else $next end)}, nodes: $nodes}}}}' \
    --args "$@" > "$dir/page.$name"
}

# stub <name>: a fresh directory of answers. Echoes it.
stub() {
  local dir="$work/$1"
  if [ -e "$dir" ]; then
    echo "  FAIL: the stub name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$dir"
  : > "$dir/calls"
  echo "$dir"
}

# run_sweep <dir> [arg...]: runs the sweep with the stand-in helper as --repair-helper; sets `out`
# and `status`. run_bare runs it with no argument but those given, and the stand-in `go` on PATH.
run_sweep() {
  local dir=$1
  shift
  run_bare "$dir" "$@" --repair-helper "$work/bin/repair"
}
run_bare() {
  local dir=$1
  shift
  set +e
  out=$(STUB_DIR="$dir" PATH="$work/gobin:$work/bin:$PATH" GH_REPO=acme/widgets SWEEP_PAUSE_SECONDS=0 \
    SWEEP_RETRY_SECONDS=0 "$sweep" "$@" 2>&1)
  status=$?
  set -e
}

# events <dir> <number>: the calls about #<number>, in order, one word each: `read` (its GraphQL
# read), `away` (a change of its base to another than main), `back` (to main) and `repair` (the
# helper on it).
events() {
  awk -v n="$2" '
    $0 ~ ("^api graphql .* -F number=" n "$") { print "read" }
    $0 ~ ("--method PATCH repos/acme/widgets/pulls/" n " -f base=main$") { print "back"; next }
    $0 ~ ("--method PATCH repos/acme/widgets/pulls/" n " -f base=") { print "away" }
    $0 ~ ("^(helper|go) .*--pull-request " n " ") { print "repair" }' "$1/calls" | paste -sd ' ' -
}

# bases <dir> <number>: the bases #<number> was given, in order, on one line.
bases() {
  if [ -f "$1/bases.$2" ]; then
    paste -sd ' ' - < "$1/bases.$2"
  fi
}

echo "case: a sweep of two pages moves the ready same-repository heads no daemon tracks, or approved, with no private-names run, and only those"
dir=$(stub mixed)
page "$dir" first 10 c1 "$(pr 1 same false 0)" "$(pr 2 same false 1)" "$(pr 3 fork false 0)" \
  "$(pr 7 same false 0 legion/INFRA-7)" "$(pr 9 same false 0 legion/INFRA-9 '' APPROVED)"
page "$dir" c1 10 "" "$(pr 4 same true 0)" "$(pr 5 same false 0)" "$(pr 6 same false 0)" \
  "$(pr 8 same false 0 legion/not-a-key)" "$(pr 10 same false 0 legion/INFRA-10 '' CHANGES_REQUESTED)"
run_sweep "$dir"
check "exits 0" "$(is "$status" 0)"
check "asks for the head's check runs named private-names alone" \
  "$(contains "$(cat "$dir/query")" 'checkRuns(filterBy: {checkName: "private-names"}, first: 1)')"
check "reads them from the head's GitHub Actions check suites alone" \
  "$(contains "$(cat "$dir/query")" 'checkSuites(first: 50, filterBy: {appId: 15368})')"
check "asks for each head's branch and review decision" \
  "$(contains "$(cat "$dir/query")" 'headRefName headRefOid reviewDecision')"
check "asks whether each pull request is in the merge queue, in the listing and in the read before a change" \
  "$(is "$(contains "$(cat "$dir/query")" 'isInMergeQueue'):$(contains "$(cat "$dir/query-one")" 'isInMergeQueue')" true:true)"
# shellcheck disable=SC2016 # \$after is the query's own variable, matched as text
check "asks for 10 pull requests a page, the size GitHub answers" \
  "$(contains "$(cat "$dir/query")" 'pullRequests(states: OPEN, baseRefName: "main", first: 10, after: \$after)')"
check "reads the second page by the first page's cursor" "$(contains "$(cat "$dir/calls")" '^api graphql .* -f after=c1$')"
check "makes the temporary base at main's tip" "$(is "$(cat "$dir/made" 2> /dev/null)" "$temp $main_sha")"
for number in 1 5 6 8 9; do
  check "reads #$number again, runs the helper on its head, then moves it to the temporary base and back to main" \
    "$(is "$(events "$dir" "$number"):$(bases "$dir" "$number")" "read repair away back:$temp main")"
done
check "sends the base alone, so no title or body changes" \
  "$(is "$(grep -c -- '--method PATCH' "$dir/calls"):$(grep -c -E -- '--method PATCH .*(title|body|--input)' "$dir/calls" || true)" 10:0)"
check "runs the helper on the head it reads before the change, with the floor and --apply, and no edit time" \
  "$(contains "$(cat "$dir/calls")" "^helper edit repair --repo acme/widgets --pull-request 1 --head $(sha 1) --keep-calls 5000 --apply$")"
for number in 2 3 4 7 10; do
  check "reads #$number no more and changes nothing of it" "$(is "$(events "$dir" "$number"):$(bases "$dir" "$number")" ":")"
done
check "deletes the temporary base, last" \
  "$(is "$(cat "$dir/deleted" 2> /dev/null):$(grep -v '^sleep' "$dir/calls" | tail -n 1)" "$temp:api --method DELETE repos/acme/widgets/git/refs/heads/$temp")"
check "counts what it did with each" \
  "$(contains "$out" '^private-names-sweep: 10 open pull requests into main listed: 1 from forks, 1 drafts, 0 in the merge queue and 2 not yet approved on a branch a Legion daemon tracks passed over, 1 already carry a private-names check run, 0 changed since the listing, 5 moved to the temporary base and back, 1 of them approved on a tracked branch; of their pr-title.yaml rows 0 repaired, 5 needed no repair, 0 were still running$')"

echo "case: --dry-run names what it would move and changes nothing"
dir=$(stub dry-run)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 1)"
run_sweep "$dir" --dry-run
check "exits 0" "$(is "$status" 0)"
check "names the pull request it would move" "$(contains "$out" "^private-names-sweep: would move #1 to $temp and back ")"
check "makes no REST call, no change and no helper call" "$(is "$(grep -c -v '^api graphql' "$dir/calls" || true)" 0)"
check "counts it as would move" "$(contains "$out" ' 1 would move to the temporary base and back, 0 of them approved on a tracked branch$')"

echo "case: a task's branch, at the first give of its slug or a later one, is tracked as an issue's own is: passed over until approved"
dir=$(stub task-branches)
slug40=$(printf 'x%.0s' {1..40})
page "$dir" first 8 "" \
  "$(pr 1 same false 0 legion/ACME-7.text-workflows '' CHANGES_REQUESTED)" \
  "$(pr 2 same false 0 legion/ACME-7.text-workflows.2 '' CHANGES_REQUESTED)" \
  "$(pr 3 same false 0 legion/ACME-3.9)" \
  "$(pr 4 same false 0 "legion/ACME-4.$slug40" '' REVIEW_REQUIRED)" \
  "$(pr 5 same false 0 legion/ACME-5.lock-free.10)" \
  "$(pr 6 same false 0 legion/ACME-6.text-workflows '' APPROVED)" \
  "$(pr 7 same false 0 legion/ACME-9.text-workflows.2 '' APPROVED)" \
  "$(pr 8 same false 0 legion/ACME-8.text-workflows.2 '' APPROVED)"
pr 8 same false 0 legion/ACME-8.text-workflows.2 '' CHANGES_REQUESTED > "$dir/pr.8"
run_sweep "$dir"
check "exits 0" "$(is "$status" 0)"
check "a task's branch at the first give of its slug, changes requested: no read, no repair and no change of base" \
  "$(is "$(events "$dir" 1):$(bases "$dir" 1)" ":")"
check "a task's branch at the second give of its slug, changes requested: no read, no repair and no change of base" \
  "$(is "$(events "$dir" 2):$(bases "$dir" 2)" ":")"
check "a one-character slug, a 40-character slug, and a slug that only starts with a reserved word at give 10: each passed over unchanged" \
  "$(is "$(events "$dir" 3)$(bases "$dir" 3):$(events "$dir" 4)$(bases "$dir" 4):$(events "$dir" 5)$(bases "$dir" 5)" "::")"
for number in 6 7; do
  check "an approved task's branch (#$number): read again, the helper on its head, then moved to the temporary base and back to main" \
    "$(is "$(events "$dir" "$number"):$(bases "$dir" "$number")" "read repair away back:$temp main")"
done
check "a task's branch approved at the listing and not at its read before the change: passed over there, with no repair and no change of base" \
  "$(is "$(events "$dir" 8):$(bases "$dir" 8):$(contains "$out" '^private-names-sweep: passed over #8 at its read before the change: tracked ')" "read::true")"
check "counts the unapproved ones as tracked, and the moved ones as approved on a tracked branch" \
  "$(contains "$out" '^private-names-sweep: 8 open pull requests into main listed: 0 from forks, 0 drafts, 0 in the merge queue and 6 not yet approved on a branch a Legion daemon tracks passed over, 0 already carry a private-names check run, 0 changed since the listing, 2 moved to the temporary base and back, 2 of them approved on a tracked branch;')"
dir=$(stub task-branches-dry-run)
cp "$work/task-branches/page.first" "$dir/page.first"
run_sweep "$dir" --dry-run
check "--dry-run would move the approved ones alone, and counts them as approved on a tracked branch" \
  "$(is "$(contains "$out" 'would move #[1-5] '):$(contains "$out" ' 5 not yet approved on a branch a Legion daemon tracks passed over, .* 3 would move to the temporary base and back, 3 of them approved on a tracked branch$')" false:true)"

echo "case: a branch of any other shape is no daemon's: moved though not approved"
dir=$(stub untracked-branches)
untracked=(legion/ACME-1.removing legion/ACME-2.join legion/ACME-3.lock.2 legion/ACME-4.join.2
  "legion/ACME-5.${slug40}x" legion/ACME-6.-text legion/ACME-7.Text legion/ACME-8.text_workflows
  legion/ACME-9.text-workflows.1 legion/ACME-10.text-workflows.02 legion/ACME-11.text-workflows.2.3
  legion/ACME-12.text-workflows/x legion/acme-13.text-workflows legion/ACME.text-workflows)
nodes=()
for ((i = 0; i < ${#untracked[@]}; i++)); do
  nodes+=("$(pr $((i + 1)) same false 0 "${untracked[i]}" '' CHANGES_REQUESTED)")
done
page "$dir" first ${#untracked[@]} "" "${nodes[@]}"
run_sweep "$dir"
check "exits 0" "$(is "$status" 0)"
for ((i = 0; i < ${#untracked[@]}; i++)); do
  check "${untracked[i]}, changes requested: read again, the helper on its head, then moved to the temporary base and back to main" \
    "$(is "$(events "$dir" $((i + 1))):$(bases "$dir" $((i + 1)))" "read repair away back:$temp main")"
done
check "counts none as tracked" \
  "$(contains "$out" " 0 not yet approved on a branch a Legion daemon tracks passed over, .* ${#untracked[@]} moved to the temporary base and back, 0 of them approved on a tracked branch;")"

echo "case: a page that fails with a resource limit or a server error is asked again"
dir=$(stub list-retried)
page "$dir" first 1 "" "$(pr 1 same false 1)"
printf '%s\n' 'gh: Resource limits for this query exceeded.' 'gh: Bad Gateway (HTTP 502)' > "$dir/list-failures"
run_sweep "$dir"
check "two failures, then the page: exits 0" "$(is "$status" 0)"
check "asks the page three times" "$(is "$(grep -c '^api graphql' "$dir/calls")" 3)"
check "says why it asks again" "$(contains "$out" 'a page of the listing failed (gh: Resource limits for this query exceeded.); asking again in 0s (try 2 of 3)')"

echo "case: a listing that fails three times, fails another way, or holds no list is UNKNOWN and changes nothing"
dir=$(stub list-fails)
page "$dir" first 1 "" "$(pr 1 same false 0)"
printf 'gh: Resource limits for this query exceeded.\n%.0s' 1 2 3 > "$dir/list-failures"
run_sweep "$dir"
check "a resource limit on every try: exits 1" "$(is "$status" 1)"
check "says UNKNOWN after the third try" \
  "$(contains "$out" 'UNKNOWN: the open pull requests into main of acme/widgets could not be listed (gh: Resource limits for this query exceeded., try 3 of 3)')"
check "changes nothing" "$(is "$(grep -c -E 'PATCH|POST' "$dir/calls" || true)" 0)"
dir=$(stub list-unauthorized)
page "$dir" first 1 "" "$(pr 1 same false 0)"
echo 'gh: Bad credentials (HTTP 401)' > "$dir/list-failures"
run_sweep "$dir"
check "another failure: exits 1 at once, after one try" \
  "$(is "$status:$(grep -c '^api graphql' "$dir/calls")" 1:1)"
dir=$(stub list-not-a-list)
printf '{"data":{"repository":{"pullRequests":null}}}\n' > "$dir/page.first"
run_sweep "$dir"
check "a page with no list: exits 1, UNKNOWN" "$(is "$status:$(contains "$out" 'UNKNOWN: GitHub answered the listing')" 1:true)"
dir=$(stub list-no-cursor)
page "$dir" first 2 "" "$(pr 1 same false 0)"
jq '.data.repository.pullRequests.pageInfo.hasNextPage = true' "$dir/page.first" > "$dir/page.json"
mv "$dir/page.json" "$dir/page.first"
run_sweep "$dir"
check "a page that says more follow and names no cursor: exits 1, UNKNOWN, and changes nothing" \
  "$(is "$status:$(contains "$out" 'UNKNOWN: a page of acme/widgets.s open pull requests says more follow and names no cursor'):$(grep -c PATCH "$dir/calls" || true)" 1:true:0)"

echo "case: a head whose last commit is not the head stops the sweep there"
dir=$(stub not-the-head)
page "$dir" first 2 "" "$(pr 1 same false 0 topic-1 "$(sha 99)")" "$(pr 2 same false 0)"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "names the head and the commit it read" "$(contains "$out" 'UNKNOWN: #1.s last commit read 0*99, not its head 0*1, so the sweep stopped there')"
check "changes nothing past it" "$(is "$(grep -c -E 'PATCH|POST' "$dir/calls" || true)" 0)"

echo "case: a change of base whose answer carries no budget stops the sweep once the base is main again"
dir=$(stub no-budget)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
touch "$dir/no-budget.1"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "says the budget left is unknown" "$(contains "$out" 'UNKNOWN: #1.s change of base answered no X-RateLimit-Remaining or X-RateLimit-Limit')"
check "sets #1's base back to main first" "$(is "$(bases "$dir" 1)" "$temp main")"
check "changes nothing after it, and deletes the temporary base" \
  "$(is "$(bases "$dir" 2):$(cat "$dir/deleted" 2> /dev/null)" ":$temp")"
dir=$(stub no-budget-at-start)
page "$dir" first 1 "" "$(pr 1 same false 0)"
echo none > "$dir/budget"
run_sweep "$dir"
check "a read of main's tip with no budget: exits 1, UNKNOWN, and makes and changes nothing" \
  "$(is "$status:$(contains "$out" 'UNKNOWN: the read of main.s tip answered no X-RateLimit-Remaining or X-RateLimit-Limit'):$(grep -c -E 'PATCH|POST' "$dir/calls" || true)" 1:true:0)"

echo "case: a floor that is no whole number is refused before anything is read"
dir=$(stub floor-not-a-number)
SWEEP_KEEP_CALLS=lots run_sweep "$dir"
check "exits 2, names the variable, and calls nothing" \
  "$(is "$status:$(contains "$out" "SWEEP_KEEP_CALLS must be a whole number of REST calls, not 'lots'"):$(wc -l < "$dir/calls")" 2:true:0)"

echo "case: a change of base GitHub refuses is named, and the others still move"
dir=$(stub edit-fails)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
echo 'gh: Validation Failed (HTTP 422)' > "$dir/patch-failures.1"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "moves the other" "$(is "$(events "$dir" 2):$(bases "$dir" 2)" "read repair away back:$temp main")"
check "sets back no base GitHub refused to change" "$(is "$(events "$dir" 1):$(bases "$dir" 1)" "read repair away:")"
check "names the one it could not move" "$(contains "$out" ' 0 of them approved on a tracked branch, 1 could not be moved (#1); of their')"
check "deletes the temporary base, since #1 never left main" "$(is "$(cat "$dir/deleted" 2> /dev/null)" "$temp")"

echo "case: a 403 or 429 stops the sweep where it is"
for code in 403 429; do
  dir=$(stub "refused-$code")
  page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
  echo "gh: refused (HTTP $code)" > "$dir/patch-failures.1"
  run_sweep "$dir"
  check "a change of base refused with $code: exits 1" "$(is "$status" 1)"
  check "says it stopped, why, and what it left" \
    "$(contains "$out" "stopped: GitHub refused #1's change of base to $temp with HTTP $code.*; left unswept: #1 #2$")"
  check "changes nothing after it, and deletes the temporary base" \
    "$(is "$(events "$dir" 2):$(cat "$dir/deleted" 2> /dev/null)" ":$temp")"
done
dir=$(stub refused-read)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
echo 'gh: API rate limit exceeded (HTTP 403)' > "$dir/fail-read.1"
run_sweep "$dir"
check "a read refused with 403: exits 1 and changes nothing after it" \
  "$(is "$status:$(grep -c PATCH "$dir/calls" || true)" 1:0)"

echo "case: no base changes unless the budget, less that change and its restoration, stays at or over a third of the limit"
dir=$(stub budget)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
echo '5006 15000' > "$dir/budget"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "says how many calls are left, of what, the floor, and what it left" \
  "$(contains "$out" 'stopped before #2: 4998 of the 15000 REST calls of this hour are left, .* under the 5000 kept for other sessions.*; left unswept: #2$')"
check "moves the first, and of #2 only reads it and runs the helper, changing no base" \
  "$(is "$(bases "$dir" 1):$(bases "$dir" 2):$(events "$dir" 2)" "$temp main::read repair")"
dir=$(stub budget-reserve)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
echo '5009 15000' > "$dir/budget"
run_sweep "$dir"
check "it keeps the restoration's call: 5001 left over a floor of 5000 room for the change alone, so it stops before #2's change" \
  "$(is "$status:$(contains "$out" 'stopped before #2: 5001 of the 15000'):$(bases "$dir" 2):$(events "$dir" 2)" "1:true::read repair")"
dir=$(stub budget-helper)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
echo 4000 > "$dir/repair-calls"
run_sweep "$dir"
check "it reads the budget the helper reports, not a fixed cost: 4000 calls spent there stop it before #1's change" \
  "$(is "$status:$(contains "$out" 'stopped before #1: 4998 of the 15000'):$(events "$dir" 1):$(bases "$dir" 1)" "1:true:read repair:")"
dir=$(stub budget-small-token)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
echo '4999 5000' > "$dir/budget"
run_sweep "$dir"
check "a token of 5000 an hour with 4999 left goes on: exits 0, both moved" \
  "$(is "$status:$(bases "$dir" 2)" "0:$temp main")"
dir=$(stub budget-floor-set)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
echo '4999 5000' > "$dir/budget"
SWEEP_KEEP_CALLS=6000 run_sweep "$dir"
check "SWEEP_KEEP_CALLS sets the floor: exits 1 before it makes the temporary base or changes a base" \
  "$(is "$status:$([ -e "$dir/made" ] && echo made || echo none):$(grep -c PATCH "$dir/calls" || true)" 1:none:0)"
dir=$(stub budget-floor-to-helper)
page "$dir" first 1 "" "$(pr 1 same false 0)"
SWEEP_KEEP_CALLS=100 run_sweep "$dir"
check "it passes the floor set to the helper" "$(contains "$(cat "$dir/calls")" '^helper .* --keep-calls 100 --apply$')"
dir=$(stub budget-helper-none)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
touch "$dir/repair-no-rate"
run_sweep "$dir"
check "a helper that reports no budget: exits 1, UNKNOWN, and changes nothing after it" \
  "$(is "$status:$(contains "$out" 'UNKNOWN: the repair helper reported no budget after #1'):$(bases "$dir" 1):$(events "$dir" 2)" 1:true::)"

echo "case: a pull request in the merge queue is passed over before any change"
dir=$(stub queued)
page "$dir" first 3 "" "$(pr 1 same false 0 | jq -c '.isInMergeQueue = true')" "$(pr 2 same false 0)" "$(pr 3 same false 0)"
pr 2 same false 0 | jq -c '.isInMergeQueue = true' > "$dir/pr.2"
run_sweep "$dir"
check "exits 0" "$(is "$status" 0)"
check "passes over one the listing shows queued, without reading it again" "$(is "$(events "$dir" 1):$(bases "$dir" 1)" ":")"
check "passes over one queued since the listing, at its read before the change" "$(is "$(events "$dir" 2):$(bases "$dir" 2)" "read:")"
check "moves the other" "$(is "$(events "$dir" 3)" "read repair away back")"
check "counts both as queued" "$(contains "$out" ' 2 in the merge queue and 0 not yet approved .* 1 moved to the temporary base and back')"

echo "case: a base is set back to main even when a change fails"
dir=$(stub away-server-error)
page "$dir" first 1 "" "$(pr 1 same false 0)"
echo 'gh: Bad Gateway (HTTP 502)' > "$dir/patch-failures.1"
run_sweep "$dir"
check "a change away that failed with no refusal (it may have landed): sets the base to main all the same" \
  "$(is "$(events "$dir" 1):$(bases "$dir" 1)" "read repair away back:main")"
check "names it, exits 1, and deletes the temporary base" \
  "$(is "$status:$(contains "$out" ', 1 could not be moved (#1);'):$(cat "$dir/deleted" 2> /dev/null)" "1:true:$temp")"
dir=$(stub back-retried)
page "$dir" first 1 "" "$(pr 1 same false 0)"
printf '%s\n' - 'gh: Bad Gateway (HTTP 502)' > "$dir/patch-failures.1"
run_sweep "$dir"
check "a return that fails once is tried again: the helper ran first, the base is main, exits 0" \
  "$(is "$(events "$dir" 1):$(bases "$dir" 1):$status" "read repair away back back:$temp main:0")"

echo "case: a base that cannot be set back is named, and its temporary base kept"
dir=$(stub back-fails)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
printf '%s\n' - 'gh: Validation Failed (HTTP 422)' 'gh: Validation Failed (HTTP 422)' > "$dir/patch-failures.1"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "names #1, why, and the base it is left on" \
  "$(contains "$out" "#1's base could not be set back to main (gh: Validation Failed (HTTP 422)): it is still $temp")"
check "runs the helper on #1 before its change, and moves #2" \
  "$(is "$(events "$dir" 1)|$(events "$dir" 2)" "read repair away back back|read repair away back")"
check "keeps the temporary base, naming what stands on it" \
  "$(is "$(contains "$out" "kept $temp, still the base of #1"):$([ -e "$dir/deleted" ] && echo deleted || echo kept):$(grep -c DELETE "$dir/calls" || true)" true:kept:0)"
check "counts it" "$(contains "$out" ', 1 could not be moved back to main (#1);')"
dir=$(stub back-refused)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
printf '%s\n' - 'gh: refused (HTTP 403)' 'gh: refused (HTTP 403)' > "$dir/patch-failures.1"
run_sweep "$dir"
check "a return refused with 403 twice: names it, stops, keeps the temporary base, and changes nothing after it" \
  "$(is "$status:$(contains "$out" "#1's base could not be set back to main"):$(contains "$out" "stopped: GitHub refused #1's return to main with HTTP 403"):$(contains "$out" "kept $temp, still the base of #1"):$(events "$dir" 2)" 1:true:true:true:)"

echo "case: an interrupt between the change away and the return keeps the temporary base"
dir=$(stub interrupted)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
touch "$dir/interrupt-after-away.1"
run_sweep "$dir"
check "exits non-zero" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "sends #1 the change away alone, and nothing of #2" "$(is "$(bases "$dir" 1):$(events "$dir" 2)" "$temp:")"
check "keeps the temporary base, naming what stands on it" \
  "$(is "$(contains "$out" "kept $temp, still the base of #1"):$([ -e "$dir/deleted" ] && echo deleted || echo kept):$(grep -c DELETE "$dir/calls" || true)" true:kept:0)"

echo "case: a pull request that changed since the listing, or under the change, is not taken for the one listed"
dir=$(stub changed)
page "$dir" first 4 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)" "$(pr 3 same false 0)" "$(pr 4 same false 0)"
pr 1 same false 0 | jq -c --arg s "$(sha 91)" '.headRefOid = $s | .commits.nodes[0].commit.oid = $s' > "$dir/pr.1"
pr 2 same false 0 | jq -c '.baseRefName = "release"' > "$dir/pr.2"
pr 3 same false 0 | jq -c '.state = "MERGED"' > "$dir/pr.3"
sha 94 > "$dir/head-after.4"
run_sweep "$dir"
check "exits 0" "$(is "$status" 0)"
check "a new head, another base or a merge since the listing: read, and nothing changed" \
  "$(is "$(events "$dir" 1)|$(events "$dir" 2)|$(events "$dir" 3)|$(bases "$dir" 1)$(bases "$dir" 2)$(bases "$dir" 3)" "read|read|read|")"
check "a head that moved under the change: the base is set back, and the helper ran on the head read before the change" \
  "$(is "$(bases "$dir" 4):$(contains "$(cat "$dir/calls")" "^helper .* --pull-request 4 --head $(sha 4) ")" "$temp main:true")"
check "says which head moved" "$(contains "$out" "#4's head moved from $(sha 4) to $(sha 94)")"
check "counts them" "$(contains "$out" ' 3 changed since the listing, 1 moved to the temporary base and back')"

echo "case: the helper's outcome on the head's pr-title.yaml row, read before the change away, is printed, and a refusal named"
dir=$(stub legacy)
page "$dir" first 5 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)" "$(pr 3 same false 0)" "$(pr 4 same false 0)" "$(pr 5 same false 0)"
echo '{"result": "repaired", "run": 11, "attempt": 1, "conclusion": "failure", "new_attempt": 2, "reason": "run 11 attempt 1 started before the title edit"}' > "$dir/repair.1"
echo '{"result": "legacy-passed", "run": 12, "conclusion": "success", "reason": "run 12 newest attempt concluded success"}' > "$dir/repair.2"
echo '{"result": "current-text", "run": 13, "conclusion": "failure", "reason": "no title or body edit came after run 13"}' > "$dir/repair.3"
echo '{"result": "error", "reason": "GET runs: HTTP 502"}' > "$dir/repair.4"
echo '{"result": "deferred", "run": 15, "status": "queued", "reason": "run 15 attempt 1 is queued"}' > "$dir/repair.5"
run_sweep "$dir"
check "a failed row repaired: prints the outcome" "$(contains "$out" "^private-names-sweep: #1's pr-title.yaml row: repaired: run 11 attempt 1 started before the title edit$")"
check "a passing row left alone: prints it, and calls nothing more on #2 than its move" \
  "$(is "$(contains "$out" "^private-names-sweep: #2's pr-title.yaml row: legacy-passed: run 12"):$(events "$dir" 2)" "true:read repair away back")"
check "a refusal and an error: printed" \
  "$(is "$(contains "$out" "#3's pr-title.yaml row: current-text: no title or body edit came after run 13"):$(contains "$out" "#4's pr-title.yaml row: error: GET runs: HTTP 502")" true:true)"
check "counts each, names the rows not repaired, and exits 1" \
  "$(is "$status:$(contains "$out" '; of their pr-title.yaml rows 1 repaired, 1 needed no repair, 1 were still running, 2 were not repaired (#3 current-text, #4 error)$')" 1:true)"
check "a row still running: printed, counted as still running above, and #5 still moved after the helper" \
  "$(is "$(contains "$out" "^private-names-sweep: #5's pr-title.yaml row: deferred: run 15 attempt 1 is queued$"):$(events "$dir" 5)" "true:read repair away back")"
dir=$(stub legacy-helper-fails)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
echo 'pr-title-repair: no document could be written' > "$dir/repair-exit.1"
run_sweep "$dir"
check "a helper that exits with no outcome: names it, and stops UNKNOWN before #1's change" \
  "$(is "$status:$(contains "$out" "#1's pr-title.yaml row: failed: the helper exited 1 with no outcome (pr-title-repair: no document could be written)"):$(contains "$out" 'UNKNOWN: the repair helper reported no budget after #1'):$(bases "$dir" 1):$(events "$dir" 2)" 1:true:true::)"

echo "case: --pull-request sweeps that one pull request alone, under the same rules"
dir=$(stub one)
page "$dir" first 3 "" "$(pr 1 same false 0)" "$(pr 2 same true 0)" "$(pr 3 same false 0)"
run_sweep "$dir" --pull-request 3
check "exits 0" "$(is "$status" 0)"
check "lists it alone, by its own read, and moves it" \
  "$(is "$(grep -c 'pullRequests(states' "$dir/calls" || true):$(events "$dir" 3):$(events "$dir" 1)" "0:read read repair away back:")"
check "counts one" "$(contains "$out" '^private-names-sweep: 1 open pull requests into main listed: .* 1 moved to the temporary base and back')"
dir=$(stub one-draft)
page "$dir" first 3 "" "$(pr 1 same false 0)" "$(pr 2 same true 0)" "$(pr 3 same false 0)"
run_sweep "$dir" --pull-request 2
check "a draft named is passed over all the same: exits 0, nothing changed" \
  "$(is "$status:$(grep -c -E 'PATCH|POST' "$dir/calls" || true):$(contains "$out" ' 1 drafts, ')" 0:0:true)"
dir=$(stub one-closed)
pr 4 same false 0 | jq -c '.state = "CLOSED"' > "$dir/pr.4"
run_sweep "$dir" --pull-request 4
check "one not open into main: lists none, says why, exits 0" \
  "$(is "$status:$(contains "$out" '#4 is not an open pull request into main (state CLOSED, base main)'):$(contains "$out" '^private-names-sweep: 0 open pull requests into main listed:')" 0:true:true)"

echo "case: the helper runs from one fixed argument vector, never shell text"
dir=$(stub helper-path)
page "$dir" first 1 "" "$(pr 1 same false 0)"
odd="$work/odd dir \$(touch pwned); x"
mkdir -p "$odd"
cp "$work/bin/repair" "$odd/repair"
run_bare "$dir" --repair-helper "$odd/repair"
check "a --repair-helper path with spaces, \$( and ; runs as that one file: exits 0, the helper ran" \
  "$(is "$status:$(grep -c '^helper edit repair ' "$dir/calls")" 0:1)"
dir=$(stub helper-default)
page "$dir" first 1 "" "$(pr 1 same false 0)"
run_bare "$dir"
check "with none, it runs go -C <repository root>/tools run ./ci/cmd/pr-title-repair" \
  "$(is "$status:$(grep '^go ' "$dir/calls")" "0:go -C $root/tools run ./ci/cmd/pr-title-repair edit repair --repo acme/widgets --pull-request 1 --head $(sha 1) --keep-calls 5000 --apply")"

echo "case: the temporary base is a branch the sweep makes, and never one that exists"
dir=$(stub temporary-base)
page "$dir" first 1 "" "$(pr 1 same false 0)"
run_sweep "$dir" --temporary-base scratch/sweep-base
check "--temporary-base names it: made at main's tip, the base for the change, deleted" \
  "$(is "$(cat "$dir/made"):$(bases "$dir" 1):$(cat "$dir/deleted")" "scratch/sweep-base $main_sha:scratch/sweep-base main:scratch/sweep-base")"
dir=$(stub temporary-base-exists)
page "$dir" first 1 "" "$(pr 1 same false 0)"
echo 'gh: Reference already exists (HTTP 422)' > "$dir/fail-create"
run_sweep "$dir"
check "one that exists: exits 1, says so, changes no base and deletes no branch" \
  "$(is "$status:$(contains "$out" "$temp could not be made at main's tip"):$(grep -c -E 'PATCH|DELETE' "$dir/calls" || true)" 1:true:0)"
dir=$(stub temporary-base-undeleted)
page "$dir" first 1 "" "$(pr 1 same false 0)"
echo 'gh: Not Found (HTTP 404)' > "$dir/fail-delete"
run_sweep "$dir"
check "one it cannot delete: names it and exits 1" \
  "$(is "$status:$(contains "$out" "$temp could not be deleted (gh: Not Found (HTTP 404))")" 1:true)"

echo "case: it pauses before each change, the repair, and each branch it makes or deletes"
dir=$(stub pause)
page "$dir" first 1 "" "$(pr 1 same false 0)"
run_sweep "$dir"
check "five writes, each after a pause" \
  "$(is "$(grep -c -E -- '--method (PATCH|POST|DELETE) |^helper ' "$dir/calls"):$(awk '/--method (PATCH|POST|DELETE) |^helper / && prev != "sleep 0" { n++ } { prev = $0 } END { print n + 0 }' "$dir/calls")" 5:0)"

echo "case: a listing short of GitHub's total is UNKNOWN"
dir=$(stub short)
page "$dir" first 3 "" "$(pr 1 same false 1)"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "names both counts" "$(contains "$out" 'UNKNOWN: listed 1 of the 3 open pull requests GitHub counts')"

echo "case: a listing of none says 0"
dir=$(stub none)
page "$dir" first 0 ""
run_sweep "$dir"
check "exits 0" "$(is "$status" 0)"
check "says 0 listed" "$(contains "$out" '^private-names-sweep: 0 open pull requests into main listed:')"
check "makes no temporary base and calls nothing but the listing" "$(is "$(grep -c -v '^api graphql' "$dir/calls" || true)" 0)"

echo "case: an argument but the options, or an option value it cannot use"
dir=$(stub bad-argument)
run_sweep "$dir" --apply
check "exits 2 with the usage, and calls nothing" "$(is "$status:$(wc -l < "$dir/calls")" 2:0)"
for args in "--pull-request 12a" "--pull-request" "--temporary-base main" "--temporary-base -x" "--repair-helper $work/absent"; do
  dir=$(stub "bad-value-$(printf '%s' "$args" | tr -c 'a-z0-9' -)")
  # shellcheck disable=SC2086 # each word of args is one argument
  run_bare "$dir" $args
  check "$args: exits 2, and calls nothing" "$(is "$status:$(wc -l < "$dir/calls")" 2:0)"
done

summary "private-names-sweep.sh"
