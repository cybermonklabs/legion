#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/bin"
ln -s "$(command -v bash)" "$work/bin/Runner.Worker"
real_date=$(command -v date)

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
fixture=$GH_READ_TEST_DIR
reset=$(<"$fixture/reset")
case "$1 $2" in
  'api graphql')
    [ $# -eq 4 ] && [ "$3" = --input ] || exit 3
    if [ "$4" = "$fixture/first-request.json" ]; then
      printf '%s\n' first_page >> "$fixture/calls"
      cp -- "$4" "$fixture/first-attempt.json"
      cat "$fixture/first-response.json"
      exit 0
    fi
    printf '%s\n' graphql >> "$fixture/calls"
    if [ -e "$fixture/attempt.json" ]; then
      cp -- "$4" "$fixture/retry.json"
    else
      cp -- "$4" "$fixture/attempt.json"
    fi
    if [ "$(date +%s)" -lt "$reset" ]; then
      message=$(<"$fixture/refusal")
      jq -nc --arg message "$message" '{data: null, errors: [{type: "RATE_LIMITED", message: $message}]}'
      printf 'gh: %s\n' "$message" >&2
      exit 1
    fi
    cat "$fixture/response.json"
    ;;
  'api rate_limit')
    [ $# -eq 4 ] && [ "$3" = --jq ] || exit 3
    printf '%s\n' rate_limit >> "$fixture/calls"
    printf '{"resources":{"core":{"remaining":50,"reset":%s},"graphql":{"remaining":0,"reset":%s}}}\n' \
      "$reset" "$reset" | jq -r "$4"
    ;;
  *) exit 3 ;;
esac
SH
cat > "$work/bin/date" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$#" -eq 1 ] && [ "$1" = +%s ]; then
  cat "$GH_READ_TEST_DIR/now"
else
  exec "$GH_READ_TEST_DATE" "$@"
fi
SH
cat > "$work/bin/sleep" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$1" >> "$GH_READ_TEST_DIR/sleeps"
now=$(<"$GH_READ_TEST_DIR/now")
printf '%s\n' "$((now + $1))" > "$GH_READ_TEST_DIR/now"
SH
chmod +x "$work/bin/gh" "$work/bin/date" "$work/bin/sleep"

cat > "$work/read" <<'SH'
set -euo pipefail
source "$1"
fixture=$GH_READ_TEST_DIR
if [ "$2" = later ]; then
  gh_wait_reset --stderr "$fixture/gh-error" gh api graphql --input "$fixture/first-request.json" > "$fixture/first.out"
  cursor=$(jq -er '.data.viewer.repositories.pageInfo.endCursor' "$fixture/first.out")
  jq --arg cursor "$cursor" '.variables.cursor = $cursor' "$fixture/first-request.json" > "$fixture/request.json"
fi
gh_wait_reset --stderr "$fixture/gh-error" gh api graphql --input "$fixture/request.json"
SH

read_in_job() {
  local delay=$1 refusal=$2 page=$3 now
  fixture=$(mktemp -d "$work/case.XXXXXX")
  now=$(date +%s)
  printf '%s\n' "$now" > "$fixture/now"
  printf '%s\n' "$((now + delay))" > "$fixture/reset"
  printf '%s\n' "$refusal" > "$fixture/refusal"
  jq -n --arg query 'query Page($cursor: String) { viewer { repositories(first: 1, after: $cursor) { pageInfo { endCursor } } } }' \
    '{query: $query, operationName: "Page", variables: {cursor: null}}' > "$fixture/first-request.json"
  printf '%s\n' '{"data":{"viewer":{"repositories":{"pageInfo":{"endCursor":"page-two-cursor"}}}}}' > "$fixture/first-response.json"
  printf '%s\n' '{"data":{"viewer":{"repositories":{"pageInfo":{"endCursor":null}}}}}' > "$fixture/response.json"
  if [ "$page" = later ]; then
    jq '.variables.cursor = "page-two-cursor"' "$fixture/first-request.json" > "$fixture/expected-request.json"
  else
    cp -- "$fixture/first-request.json" "$fixture/request.json"
    cp -- "$fixture/first-request.json" "$fixture/expected-request.json"
  fi
  : > "$fixture/calls"
  : > "$fixture/sleeps"
  : > "$fixture/gh-error"
  status=0
  env -u GH_READ_GH -u GH_READ_PERMANENT PATH="$work/bin:$PATH" RUNNER_TEMP="$work" \
    GH_READ_TEST_DIR="$fixture" GH_READ_TEST_DATE="$real_date" JOB_TIMEOUT_MINUTES=1 STEP_TIMEOUT_MINUTES= \
    "$work/bin/Runner.Worker" -c 'bash "$@" & wait "$!"' worker "$work/read" "$script_dir/gh-read.sh" "$page" \
    > "$fixture/out" 2> "$fixture/err" || status=$?
}

check_retry() {
  check "returns only the successful response on stdout for $2" \
    "$([ "$status" -eq 0 ] && cmp -s "$fixture/response.json" "$fixture/out" && echo true || echo false)"
  check 'looks up the reset once and repeats the same request' \
    "$(is "$(<"$fixture/calls")" "$1")"
  check "retries the byte-identical JSON request for $2" \
    "$(cmp -s "$fixture/expected-request.json" "$fixture/attempt.json" &&
      cmp -s "$fixture/attempt.json" "$fixture/retry.json" && echo true || echo false)"
  check 'waits until after the reset' "$(is "$(<"$fixture/sleeps")" 4)"
  check 'reports the reset within the job limit' \
    "$(contains "$(<"$fixture/err")" '^::warning::the API budget is spent until .*within this job')"
}

read_in_job 3 'API rate limit already exceeded for installation ID 1.' first
check_retry $'graphql\nrate_limit\ngraphql' 'the first page'
read_in_job 3 'Something went wrong while executing your query.' later
check_retry $'first_page\ngraphql\nrate_limit\ngraphql' 'the later page'
check 'reads the first page before retrying the later page' \
  "$(cmp -s "$fixture/first-request.json" "$fixture/first-attempt.json" &&
    cmp -s "$fixture/first-response.json" "$fixture/first.out" && echo true || echo false)"

read_in_job 3600 'API rate limit already exceeded for installation ID 1.' first
check 'refuses a reset beyond the deadline with no response' \
  "$([ "$status" -eq 75 ] && [ ! -s "$fixture/out" ] && echo true || echo false)"
check 'makes one request and one budget lookup without waiting' \
  "$(is "$(<"$fixture/calls"):$(<"$fixture/sleeps")" $'graphql\nrate_limit:')"
check 'reports both the reset and the job limit' \
  "$(contains "$(<"$fixture/err")" '^::error::the API budget is spent until .*, past this job')"
check 'saves the original GitHub diagnostic in the requested stderr file' \
  "$(is "$(<"$fixture/gh-error")" 'gh: API rate limit already exceeded for installation ID 1.')"
check 'keeps the original GitHub diagnostic out of the caller stderr' \
  "$(is "$(contains "$(<"$fixture/err")" '^gh: API rate limit already exceeded')" false)"

summary 'shared GitHub reader budget handling'
