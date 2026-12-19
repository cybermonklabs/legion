#!/usr/bin/env bash
# Tests for `private-names-sweep.sh`: of the open pull requests into main, it edits the body of each
# same-repository, ready one whose head's Actions check suites hold no `private-names` check run and
# that is on no `legion/<KEY>` branch or is approved, appending the marker or removing it where the
# body already ends with it, and passes over a fork's, a draft's, a daemon-tracked one not yet
# approved and one that carries the check; it lists 10 pull requests a page and asks a page again
# after a resource limit or a server error, up to three tries; --dry-run edits nothing; a listing, a
# page, a cursor, a head or a budget it cannot read is UNKNOWN and edits nothing past it; a failed
# edit is named while the others go on; a budget under a third of the limit, or under the floor set,
# stops it, and so does a 403 or 429; a floor that is no whole number is refused; and a listing of
# none says 0.
#
# A stand-in `gh` on PATH answers the script's three calls from files a case writes: the GraphQL
# listing (`api graphql`, one page a file, `page.<cursor or first>`; each line of `list-failures`
# is the error output of one failed call, in order, before the page is served), a pull request's
# REST read (`pull.<number>`, or the error output `fail-read.<number>` holds) and its edit
# (`api --include --method PATCH`, failing with the error output `fail-edit.<number>` holds, else
# keeping its body as `edited.<number>` and answering with the `X-RateLimit-Remaining` and
# `X-RateLimit-Limit` that `budget` holds, `9000 15000` by default; a `budget` holding `none` answers
# with neither header). It refuses a call of any other shape, and logs each call to `calls`.
#
# Run from anywhere: .github/scripts/private-names-sweep.test.sh
# CI runs it as //.github/scripts:private_names_sweep_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
sweep="$script_dir/private-names-sweep.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

marker='<!-- private-names: a sweep edited this body to start the private-names check -->'

mkdir -p "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
dir=$STUB_DIR
all="$*"
printf '%s\n' "${all//$'\n'/ }" >> "$dir/calls"
if [ "$1 $2" = "api graphql" ]; then
  shift 2
  after=first owner='' repo=''
  while [ $# -gt 0 ]; do
    case $1 in
      -f) case $2 in after=*) after=${2#after=} ;; query=*) printf '%s' "${2#query=}" > "$dir/query" ;; esac; shift 2 ;;
      -F) case $2 in owner=*) owner=${2#owner=} ;; repo=*) repo=${2#repo=} ;; esac; shift 2 ;;
      *) echo "stub gh: unexpected graphql argument $1" >&2; exit 64 ;;
    esac
  done
  [ "$owner/$repo" = acme/widgets ] || { echo "stub gh: listing of $owner/$repo" >&2; exit 64; }
  if [ -s "$dir/list-failures" ]; then
    head -n 1 "$dir/list-failures" >&2
    tail -n +2 "$dir/list-failures" > "$dir/list-failures.rest"
    mv "$dir/list-failures.rest" "$dir/list-failures"
    exit 1
  fi
  cat "$dir/page.$after"
  exit 0
fi
if [ "$1" = api ] && [ $# -eq 2 ] && [[ $2 =~ ^repos/acme/widgets/pulls/([0-9]+)$ ]]; then
  [ ! -e "$dir/fail-read.${BASH_REMATCH[1]}" ] || { cat "$dir/fail-read.${BASH_REMATCH[1]}" >&2; exit 1; }
  cat "$dir/pull.${BASH_REMATCH[1]}"
  exit 0
fi
if [ "$1 $2 $3 $4" = "api --include --method PATCH" ] && [[ $5 =~ ^repos/acme/widgets/pulls/([0-9]+)$ ]] &&
  [ "$6" = --input ] && [ $# -eq 7 ]; then
  number=${BASH_REMATCH[1]}
  [ ! -e "$dir/fail-edit.$number" ] || { cat "$dir/fail-edit.$number" >&2; exit 1; }
  cp "$7" "$dir/edited.$number"
  if [ "$(cat "$dir/budget" 2> /dev/null)" = none ]; then
    printf 'HTTP/2.0 200 OK\r\nContent-Type: application/json\r\n\r\n{}\n'
    exit 0
  fi
  read -r remaining limit < <(cat "$dir/budget" 2> /dev/null || echo 9000 15000)
  printf 'HTTP/2.0 200 OK\r\nX-Ratelimit-Limit: %s\r\nX-Ratelimit-Remaining: %s\r\n\r\n{}\n' "$limit" "$remaining"
  exit 0
fi
echo "stub gh: unexpected call: $*" >&2
exit 64
GH
chmod +x "$work/bin/gh"

# pr <number> <same|fork> <draft: true|false> <private-names runs on its head> [branch]
# [last commit's sha] [review decision]: one node of a listing page, its head sha derived from its
# number. The runs sit in the second of its two Actions check suites; its branch is
# `topic-<number>`, its last commit its head and its review decision none, unless given.
pr() {
  local sha
  sha=$(printf '%040d' "$1")
  jq -n --argjson n "$1" --arg sha "$sha" --argjson fork "$([ "$2" = fork ] && echo true || echo false)" \
    --argjson draft "$3" --argjson runs "$4" --arg branch "${5:-topic-$1}" --arg oid "${6:-$sha}" \
    --arg decision "${7:-}" \
    '{number: $n, isDraft: $draft, isCrossRepository: $fork, headRefName: $branch, headRefOid: $sha,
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

# body <dir> <number> <body JSON>: the REST read of a pull request.
body() { jq -n --argjson b "$3" '{body: $b}' > "$1/pull.$2"; }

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

# run_sweep <dir> [arg...]: sets `out` and `status`.
run_sweep() {
  local dir=$1
  shift
  set +e
  out=$(STUB_DIR="$dir" PATH="$work/bin:$PATH" GH_REPO=acme/widgets SWEEP_PAUSE_SECONDS=0 SWEEP_RETRY_SECONDS=0 \
    "$sweep" "$@" 2>&1)
  status=$?
  set -e
}

edited_body() { jq -r '.body' "$1/edited.$2"; }

echo "case: a sweep of two pages edits the ready same-repository heads no daemon tracks, or approved, with no private-names run, and only those"
dir=$(stub mixed)
page "$dir" first 10 c1 "$(pr 1 same false 0)" "$(pr 2 same false 1)" "$(pr 3 fork false 0)" \
  "$(pr 7 same false 0 legion/INFRA-7)" "$(pr 9 same false 0 legion/INFRA-9 '' APPROVED)"
page "$dir" c1 10 "" "$(pr 4 same true 0)" "$(pr 5 same false 0)" "$(pr 6 same false 0)" \
  "$(pr 8 same false 0 legion/not-a-key)" "$(pr 10 same false 0 legion/INFRA-10 '' CHANGES_REQUESTED)"
body "$dir" 1 '"Fixes the order.\n\nRefs LEGION-7"'
body "$dir" 5 'null'
body "$dir" 6 "$(jq -n --arg m "$marker" '"Some text.\n\n" + $m')"
body "$dir" 8 '"eight"'
body "$dir" 9 '"nine"'
run_sweep "$dir"
check "exits 0" "$(is "$status" 0)"
check "asks for the head's check runs named private-names alone" \
  "$(contains "$(cat "$dir/query")" 'checkRuns(filterBy: {checkName: "private-names"}, first: 1)')"
check "reads them from the head's GitHub Actions check suites alone" \
  "$(contains "$(cat "$dir/query")" 'checkSuites(first: 50, filterBy: {appId: 15368})')"
check "asks for each head's branch and review decision" \
  "$(contains "$(cat "$dir/query")" 'headRefName headRefOid reviewDecision')"
check "asks for 10 pull requests a page, the size GitHub answers" \
  "$(contains "$(cat "$dir/query")" 'pullRequests(states: OPEN, baseRefName: "main", first: 10, after: \$after)')"
check "reads the second page by the first page's cursor" "$(contains "$(cat "$dir/calls")" '^api graphql .* -f after=c1$')"
check "appends the marker after a blank line" \
  "$(is "$(edited_body "$dir" 1)" "$(printf 'Fixes the order.\n\nRefs LEGION-7\n\n%s' "$marker")")"
check "writes the marker alone into an empty body" "$(is "$(edited_body "$dir" 5)" "$marker")"
check "removes the marker where the body ends with it, so the body changes once more" \
  "$(is "$(edited_body "$dir" 6)" 'Some text.')"
check "edits a legion/ branch that names no issue key, which no daemon tracks" \
  "$(is "$(edited_body "$dir" 8)" "$(printf 'eight\n\n%s' "$marker")")"
check "edits an approved pull request on a tracked branch, whose head no later review need name" \
  "$(is "$(edited_body "$dir" 9 2> /dev/null)" "$(printf 'nine\n\n%s' "$marker")")"
for number in 2 3 4 7 10; do
  check "edits nothing of #$number" "$(is "$([ -e "$dir/edited.$number" ] && echo edited || echo untouched)" untouched)"
done
check "reads no body it does not edit" "$(is "$(grep -c -E '^api repos/acme/widgets/pulls/(2|3|4|7|10)$' "$dir/calls" || true)" 0)"
check "counts what it did with each" \
  "$(contains "$out" '^private-names-sweep: 10 open pull requests into main listed: 1 from forks, 1 drafts and 2 not yet approved on a legion/<KEY> branch a Legion daemon tracks passed over, 1 already carry a private-names check run, 5 edited, 1 of them approved on a tracked branch$')"

echo "case: --dry-run names what it would edit and edits nothing"
dir=$(stub dry-run)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 1)"
run_sweep "$dir" --dry-run
check "exits 0" "$(is "$status" 0)"
check "names the pull request it would edit" "$(contains "$out" '^private-names-sweep: would edit #1 ')"
check "makes no edit and reads no body" "$(is "$(grep -c -v '^api graphql' "$dir/calls" || true)" 0)"
check "counts it as would edit" "$(contains "$out" ' 1 would edit, 0 of them approved on a tracked branch$')"

echo "case: a page that fails with a resource limit or a server error is asked again"
dir=$(stub list-retried)
page "$dir" first 1 "" "$(pr 1 same false 1)"
printf '%s\n' 'gh: Resource limits for this query exceeded.' 'gh: Bad Gateway (HTTP 502)' > "$dir/list-failures"
run_sweep "$dir"
check "two failures, then the page: exits 0" "$(is "$status" 0)"
check "asks the page three times" "$(is "$(grep -c '^api graphql' "$dir/calls")" 3)"
check "says why it asks again" "$(contains "$out" 'a page of the listing failed (gh: Resource limits for this query exceeded.); asking again in 0s (try 2 of 3)')"

echo "case: a listing that fails three times, fails another way, or holds no list is UNKNOWN and edits nothing"
dir=$(stub list-fails)
page "$dir" first 1 "" "$(pr 1 same false 0)"
printf 'gh: Resource limits for this query exceeded.\n%.0s' 1 2 3 > "$dir/list-failures"
run_sweep "$dir"
check "a resource limit on every try: exits 1" "$(is "$status" 1)"
check "says UNKNOWN after the third try" \
  "$(contains "$out" 'UNKNOWN: the open pull requests into main of acme/widgets could not be listed (gh: Resource limits for this query exceeded., try 3 of 3)')"
check "edits nothing" "$(is "$(grep -c PATCH "$dir/calls" || true)" 0)"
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
check "a page that says more follow and names no cursor: exits 1, UNKNOWN, and edits nothing" \
  "$(is "$status:$(contains "$out" 'UNKNOWN: a page of acme/widgets.s open pull requests says more follow and names no cursor'):$(grep -c PATCH "$dir/calls" || true)" 1:true:0)"

echo "case: a head whose last commit is not the head stops the sweep there"
dir=$(stub not-the-head)
page "$dir" first 2 "" "$(pr 1 same false 0 topic-1 "$(printf '%040d' 99)")" "$(pr 2 same false 0)"
body "$dir" 2 '"two"'
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "names the head and the commit it read" "$(contains "$out" 'UNKNOWN: #1.s last commit read 0*99, not its head 0*1, so the sweep stopped there')"
check "edits nothing past it" "$(is "$(grep -c PATCH "$dir/calls" || true)" 0)"

echo "case: an edit whose answer carries no budget stops the sweep after it"
dir=$(stub no-budget)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
body "$dir" 1 '"one"'
body "$dir" 2 '"two"'
echo none > "$dir/budget"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "says the budget left is unknown" "$(contains "$out" 'UNKNOWN: the edit of #1 answered no X-RateLimit-Remaining or X-RateLimit-Limit')"
check "edits nothing after it" "$(is "$([ -e "$dir/edited.2" ] && echo edited || echo untouched)" untouched)"

echo "case: a floor that is no whole number is refused before anything is read"
dir=$(stub floor-not-a-number)
SWEEP_KEEP_CALLS=lots run_sweep "$dir"
check "exits 2, names the variable, and calls nothing" \
  "$(is "$status:$(contains "$out" "SWEEP_KEEP_CALLS must be a whole number of REST calls, not 'lots'"):$(wc -l < "$dir/calls")" 2:true:0)"

echo "case: a failed edit is named, and the others are still edited"
dir=$(stub edit-fails)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
body "$dir" 1 '"one"'
body "$dir" 2 '"two"'
echo 'gh: Validation Failed (HTTP 422)' > "$dir/fail-edit.1"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "edits the other" "$(is "$(edited_body "$dir" 2)" "$(printf 'two\n\n%s' "$marker")")"
check "names the one it could not edit" "$(contains "$out" ' 1 edited, 0 of them approved on a tracked branch, 1 could not be edited (#1)$')"

echo "case: a 403 or 429 stops the sweep where it is"
for code in 403 429; do
  dir=$(stub "refused-$code")
  page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
  body "$dir" 1 '"one"'
  body "$dir" 2 '"two"'
  echo "gh: refused (HTTP $code)" > "$dir/fail-edit.1"
  run_sweep "$dir"
  check "an edit refused with $code: exits 1" "$(is "$status" 1)"
  check "says it stopped, and why" "$(contains "$out" "stopped: GitHub refused #1's read or edit with HTTP $code")"
  check "edits nothing after it" "$(is "$([ -e "$dir/edited.2" ] && echo edited || echo untouched)" untouched)"
done
dir=$(stub refused-read)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
body "$dir" 2 '"two"'
echo 'gh: API rate limit exceeded (HTTP 403)' > "$dir/fail-read.1"
run_sweep "$dir"
check "a body read refused with 403: exits 1 and edits nothing after it" \
  "$(is "$status:$([ -e "$dir/edited.2" ] && echo edited || echo untouched)" 1:untouched)"

echo "case: a budget under a third of the limit stops the sweep after the edit that read it"
dir=$(stub budget)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
body "$dir" 1 '"one"'
body "$dir" 2 '"two"'
echo '4999 15000' > "$dir/budget"
run_sweep "$dir"
check "exits 1" "$(is "$status" 1)"
check "says how many calls are left, of what, and the floor" \
  "$(contains "$out" 'stopped after #1: 4999 of the 15000 REST calls of this hour are left, under the 5000 kept')"
check "edits nothing after it" "$(is "$([ -e "$dir/edited.2" ] && echo edited || echo untouched)" untouched)"
dir=$(stub budget-small-token)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
body "$dir" 1 '"one"'
body "$dir" 2 '"two"'
echo '4999 5000' > "$dir/budget"
run_sweep "$dir"
check "a token of 5000 an hour with 4999 left goes on: exits 0, both edited" \
  "$(is "$status:$([ -e "$dir/edited.2" ] && echo edited || echo untouched)" 0:edited)"
dir=$(stub budget-floor-set)
page "$dir" first 2 "" "$(pr 1 same false 0)" "$(pr 2 same false 0)"
body "$dir" 1 '"one"'
body "$dir" 2 '"two"'
echo '4999 5000' > "$dir/budget"
SWEEP_KEEP_CALLS=6000 run_sweep "$dir"
check "SWEEP_KEEP_CALLS sets the floor: exits 1 after one edit" \
  "$(is "$status:$([ -e "$dir/edited.2" ] && echo edited || echo untouched)" 1:untouched)"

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

echo "case: an argument but --dry-run"
dir=$(stub bad-argument)
run_sweep "$dir" --apply
check "exits 2 with the usage, and calls nothing" "$(is "$status:$(wc -l < "$dir/calls")" 2:0)"

summary "private-names-sweep.sh"
