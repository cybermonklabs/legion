#!/usr/bin/env bash
# The steps of .github/workflows/scratch-pg-controls.yaml: c-pg-in-target's negative controls and
# the served-result control. Temporary: it goes with bazel/postgres/testcontrols.
#
# Each step that tests runs bazel test as a unit's step does (--config=ci, linux-sandbox named,
# test outputs unzipped) and keeps, under <out>/<step>/, its BEP file (bep.json), Bazel's output
# (bazel.log) and each target's testlogs directory (testlogs/<package>/<target>/), the layout of a
# bazel-bep-* artifact. A step fails unless every result is the one it must be: a control passes
# only by failing with its own markers, so a failure of any other kind fails the step too.
#
# Usage: controls.sh <step> <out>
#   preflight  The job sets no server URL, GITHUB_ACTIONS is true (server_test.go then fails a test
#              whose URL is unset, where elsewhere it skips) and nothing answers on 127.0.0.1:5432.
#   controls   One bazel test of bazel/postgres/testcontrols: macro_test passes each test of
#              server_test.go; no_url_test, port_5432_test and without_vector_test fail, each
#              executed under linux-sandbox, after svcinit found their servers healthy, with the
#              failures their BUILD.bazel names and no case skipped; no_services_test, a plain
#              go_test tagged no-test-services, fails naming the database variable it lacks, with
#              no svcinit line, no server log and no timing line.
#   cache      //bazel/postgres:server_test, unchanged: passed and executed under --config=ci
#              (cache-first/), then passed and served from a cache under --config=ci
#              --cache_test_results=yes, in the same output base (cache-second/).
#   checksum   The PostgreSQL 18 archive of @postgresql_<cpu>, read from Bazel's module graph and
#              equal to MODULE.bazel's copy without pgvector, fetched by Bazel in a workspace of its
#              own: by its sha256, which passes, and by that sha256 with its last character
#              changed, which must fail at the checksum. The workspace keeps that sha256 out of
#              this repository's graph, which every job's query loads.
set -euo pipefail

usage="usage: controls.sh <preflight|controls|cache|checksum> <out>"
step=${1:?$usage}
out=${2:?$usage}
mkdir -p "$out"
out=$(cd "$out" && pwd)
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
cd "$root"

pkg=//bazel/postgres/testcontrols
flags=(--config=ci "--strategy=TestRunner=linux-sandbox,local" --nozip_undeclared_test_outputs)
failures=0

fail() {
  echo "::error::$*"
  failures=$((failures + 1))
}

# test_into <dir> <arg>...: bazel test with the flags above and <arg>..., its BEP file and output in
# <dir>, and each target's testlogs directory copied under <dir>/testlogs as .github/actions/bazel-test
# copies it. Sets status to Bazel's exit code.
test_into() {
  local dir=$1
  shift
  mkdir -p "$dir"
  status=0
  bazel test "${flags[@]}" --build_event_json_file="$dir/bep.json" "$@" 2>&1 | tee "$dir/bazel.log" || status=$?
  echo "bazel test ended $status"
  [ -f "$dir/bep.json" ] || return 0
  jq -r 'select(.id.testResult) | .testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$dir/bep.json" |
    sed 's|^file://||' | while IFS= read -r log; do
      logs=$(dirname -- "$log")
      [ -d "$logs" ] || continue
      mkdir -p "$dir/testlogs/${logs#*/testlogs/}"
      cp -RL -- "$logs/." "$dir/testlogs/${logs#*/testlogs/}/"
    done
}

# result <dir> <label>: the TestResult of <label> in <dir>/bep.json as one JSON object, or nothing.
result() {
  [ -f "$1/bep.json" ] || return 0
  jq -c --arg label "$2" 'select(.id.testResult and (.id.testResult.label | sub("^@@?"; "")) == $label) | .testResult' "$1/bep.json" | tail -n 1
}

# log_of <dir> <label>: the path of <label>'s test.log under <dir>/testlogs, or nothing.
log_of() {
  local uri
  uri=$(result "$1" "$2" | jq -r '.testActionOutput[]? | select(.name == "test.log") | .uri')
  [ -n "$uri" ] || return 0
  uri=${uri#file://}
  printf '%s/testlogs/%s\n' "$1" "${uri#*/testlogs/}"
}

# executed <dir> <label> <status>: <label>'s result is <status>, and it ran in this build under
# linux-sandbox with no cache serving it.
executed() {
  local json status strategy cached
  json=$(result "$1" "$2")
  if [ -z "$json" ]; then
    fail "$2: $1/bep.json holds no test result"
    return 0
  fi
  status=$(jq -r '.status' <<<"$json")
  strategy=$(jq -r '.executionInfo.strategy // ""' <<<"$json")
  cached=$(jq -r '(.cachedLocally // false) or (.executionInfo.cachedRemotely // false)' <<<"$json")
  echo "$2: status $status, strategy $strategy, served from a cache: $cached"
  [ "$status" = "$3" ] || fail "$2 ended $status, not $3"
  [ "$strategy" = linux-sandbox ] || fail "$2 ran under '$strategy', not linux-sandbox"
  [ "$cached" = false ] || fail "$2's result was served from a cache, so this run did not execute it"
}

# has <log> <text>: a line of <log> holds <text>, printed; has_re takes an extended regular
# expression; lacks fails on any line that holds <text>.
has() {
  if [ ! -f "$1" ]; then
    fail "no log at $1"
  elif grep -m 1 -F -- "$2" "$1"; then
    :
  else
    fail "$1 holds no line with: $2"
  fi
}

has_re() {
  if [ ! -f "$1" ]; then
    fail "no log at $1"
  elif grep -m 1 -E -- "$2" "$1"; then
    :
  else
    fail "$1 holds no line that matches: $2"
  fi
}

lacks() {
  if [ -f "$1" ] && grep -F -- "$2" "$1"; then
    fail "$1 holds a line with: $2"
  fi
}

# has_both <log> <text> <second text>: one line of <log> holds both.
has_both() {
  if [ ! -f "$1" ]; then
    fail "no log at $1"
  elif grep -F -- "$2" "$1" | grep -F -- "$3"; then
    :
  else
    fail "$1 holds no line with both: $2 ... $3"
  fi
}

# healthy <log> <service>: svcinit's line that <service> passed its health check comes before its
# line that it executes the test, its colours taken out.
healthy() {
  local plain at test_at
  if [ ! -f "$1" ]; then
    fail "no log at $1"
    return 0
  fi
  plain=$(sed 's/\x1b\[[0-9;]*m//g' "$1")
  at=$(grep -m 1 -n -F -- "$2 healthy!" <<<"$plain" | cut -d: -f1 || true)
  test_at=$(grep -m 1 -n -F -- "Executing test: " <<<"$plain" | cut -d: -f1 || true)
  if [ -z "$at" ] || [ -z "$test_at" ] || [ "$at" -ge "$test_at" ]; then
    fail "$1: svcinit names $2 healthy at line ${at:-none} and executes the test at line ${test_at:-none}"
  else
    echo "$1:$at: $2 healthy! (the test starts at line $test_at)"
  fi
}

# kind_of <dir> <label> <kind>: the BEP file configures <label> as a <kind> ("go_test rule").
kind_of() {
  local kind=
  [ ! -f "$1/bep.json" ] ||
    kind=$(jq -r --arg label "$2" 'select(.id.targetConfigured and (.id.targetConfigured.label | sub("^@@?"; "")) == $label) | .configured.targetKind' "$1/bep.json" | tail -n 1)
  if [ "$kind" = "$3" ]; then
    echo "$2: $kind"
  else
    fail "$2 is configured as '${kind:-nothing}', not a $3"
  fi
}

# no_server <log>: the test's outputs beside <log> hold no line of services-start.jsonl, which
# pg_server.sh, pg_ready.sh and the template helpers write, and no server log of pg_server.sh.
no_server() {
  local outputs logs
  if [ ! -f "$1" ]; then
    fail "no log at $1"
    return 0
  fi
  outputs=$(dirname -- "$1")/test.outputs
  if [ -s "$outputs/services-start.jsonl" ]; then
    fail "$outputs/services-start.jsonl holds a timing line, so a server started:"
    cat -- "$outputs/services-start.jsonl"
    return 0
  fi
  logs=$(compgen -G "$outputs/postgres-*.log" || true)
  if [ -n "$logs" ]; then
    fail "pg_server.sh wrote a server log: $logs"
  else
    echo "$outputs: no services-start.jsonl line and no postgres-*.log"
  fi
}

preflight() {
  local name
  for name in LEGION_TEST_PG_DSN DISPATCH_TEST_DATABASE_URL BROKER_TEST_DATABASE_URL \
    DISPATCH_PG_STAT_DATABASE_URL LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL; do
    [ -z "${!name:-}" ] || fail "the job sets $name, which .bazelrc's ci configuration passes to every test"
  done
  [ "${GITHUB_ACTIONS:-}" = true ] ||
    fail "GITHUB_ACTIONS is '${GITHUB_ACTIONS:-}', not true: server_test.go would skip, not fail, a test whose URL is unset"
  if (exec 3<>/dev/tcp/127.0.0.1/5432) 2>/dev/null; then
    fail "a server answers on 127.0.0.1:5432 on the runner, so port_5432_test's refused connect would prove nothing"
  else
    echo "nothing answers on 127.0.0.1:5432; no server URL is set; GITHUB_ACTIONS=true"
  fi
}

controls() {
  local dir=$out/controls log name
  test_into "$dir" "$pkg:macro_test" "$pkg:no_url_test" "$pkg:port_5432_test" "$pkg:without_vector_test" \
    "$pkg:no_services_test"
  # 3 is Bazel's exit code for a build that passed and a test that failed, as the controls must.
  [ "$status" = 3 ] || fail "bazel test ended $status, not 3 (the build passed and a test failed)"

  echo "== macro_test, the positive control: every test of server_test.go passes"
  executed "$dir" "$pkg:macro_test" PASSED
  log=$(log_of "$dir" "$pkg:macro_test")
  for name in TestTheServerAcceptsBeforeTheTestStarts TestTheURLNamesTheAssignedPort \
    TestTheServerHasItsExtensions TestTheServerHasTheJobServicesSettings \
    TestThePgStatServerPreloadsPgStatStatements; do
    has "$log" "--- PASS: $name ("
  done
  lacks "$log" "--- SKIP:"

  echo "== no_url_test: both servers healthy, no URL given, each test fails naming its variable"
  executed "$dir" "$pkg:no_url_test" FAILED
  log=$(log_of "$dir" "$pkg:no_url_test")
  healthy "$log" "@@//bazel/postgres:server"
  healthy "$log" "@@//bazel/postgres:server_pg_stat"
  has "$log" "--- FAIL: TestTheServerAcceptsBeforeTheTestStarts ("
  has "$log" "LEGION_TEST_PG_DSN is unset: //bazel/postgres:server_test sets it"
  has "$log" "--- FAIL: TestThePgStatServerPreloadsPgStatStatements ("
  has "$log" "DISPATCH_PG_STAT_DATABASE_URL is unset: //bazel/postgres:server_test sets it"
  lacks "$log" "--- PASS:"
  lacks "$log" "--- SKIP:"

  echo "== port_5432_test: the URL names 5432, not the assigned port, and its connect is refused"
  executed "$dir" "$pkg:port_5432_test" FAILED
  log=$(log_of "$dir" "$pkg:port_5432_test")
  healthy "$log" "@@//bazel/postgres:server"
  has "$log" "--- FAIL: TestTheURLNamesTheAssignedPort ("
  has "$log" 'LEGION_TEST_PG_DSN names port "5432", and svcinit assigned @@//bazel/postgres:server port "'
  has "$log" "LEGION_TEST_PG_DSN names port \"5432\", the port of CI's job service"
  has "$log" "--- FAIL: TestTheServerAcceptsBeforeTheTestStarts ("
  has_both "$log" "the first connect to the server LEGION_TEST_PG_DSN names, with no retry:" \
    "dial tcp 127.0.0.1:5432: connect: connection refused"
  lacks "$log" "--- SKIP:"

  echo "== without_vector_test: the archive without pgvector fails TestTheServerHasItsExtensions at vector"
  executed "$dir" "$pkg:without_vector_test" FAILED
  log=$(log_of "$dir" "$pkg:without_vector_test")
  healthy "$log" "@@//bazel/postgres/testcontrols:server_without_vector"
  has "$log" "--- FAIL: TestTheServerHasItsExtensions ("
  has_re "$log" 'create extension vector: ERROR: (extension "vector" is not available|could not open extension control file "[^"]*/vector\.control")'
  lacks "$log" "--- SKIP:"

  echo "== no_services_test: services stripped, tagged no-test-services; no server starts, and its database case fails naming LEGION_TEST_PG_DSN"
  executed "$dir" "$pkg:no_services_test" FAILED
  kind_of "$dir" "$pkg:no_services_test" "go_test rule"
  log=$(log_of "$dir" "$pkg:no_services_test")
  lacks "$log" "Assigning port "
  lacks "$log" " healthy!"
  no_server "$log"
  has "$log" "=== RUN   TestTheServerHasItsExtensions"
  has "$log" "LEGION_TEST_PG_DSN is unset: //bazel/postgres:server_test sets it"
  has "$log" "--- FAIL: TestTheServerHasItsExtensions ("
  lacks "$log" "--- PASS:"
  lacks "$log" "--- SKIP:"
}

cache() {
  local label=//bazel/postgres:server_test json how
  echo "== $label under --config=ci: executed"
  test_into "$out/cache-first" "$label"
  [ "$status" = 0 ] || fail "the run of $label under --config=ci ended $status, not 0"
  executed "$out/cache-first" "$label" PASSED

  echo "== $label again, --cache_test_results=yes after --config=ci: served from a cache"
  test_into "$out/cache-second" --cache_test_results=yes "$label"
  [ "$status" = 0 ] || fail "the run of $label with --cache_test_results=yes ended $status, not 0"
  json=$(result "$out/cache-second" "$label")
  if [ -z "$json" ]; then
    fail "$label: $out/cache-second/bep.json holds no test result"
    return 0
  fi
  how=$(jq -r 'if .cachedLocally == true then "cachedLocally" elif .executionInfo.cachedRemotely == true then "executionInfo.cachedRemotely" else "" end' <<<"$json")
  echo "$label: status $(jq -r .status <<<"$json"), served from a cache: ${how:-no}"
  [ "$(jq -r .status <<<"$json")" = PASSED ] || fail "$label's second result is not PASSED"
  [ -n "$how" ] || fail "$label's second result was executed again, not served from a cache"
}

# attribute <file> <name>: the one string value of attribute <name>, or of a list attribute holding
# one string, in the output of bazel mod show_repo in <file>.
attribute() {
  local values
  values=$(sed -nE "s/^  $2 = \\[?\"([^\"]*)\"\\]?,\$/\\1/p" "$1")
  if [ -z "$values" ] || [ "$(wc -l <<<"$values")" -ne 1 ]; then
    echo "::error::$1 gives no one value of $2" >&2
    return 1
  fi
  printf '%s\n' "$values"
}

checksum() {
  local dir=$out/checksum workspace cpu url sha prefix bad
  : "${RUNNER_TEMP:?controls.sh checksum makes its workspace in RUNNER_TEMP, which a runner sets}"
  mkdir -p "$dir"
  case $(uname -m) in
    aarch64 | arm64) cpu=aarch64 ;;
    x86_64) cpu=x86_64 ;;
    *)
      fail "no PostgreSQL archive is pinned for a $(uname -m) runner"
      return 0
      ;;
  esac

  echo "== the pinned archive of @postgresql_$cpu, and MODULE.bazel's copy without pgvector"
  bazel mod show_repo --lockfile_mode=error "@postgresql_$cpu" | tee "$dir/postgresql_$cpu.txt"
  bazel mod show_repo --lockfile_mode=error "@postgresql_without_vector_$cpu" | tee "$dir/postgresql_without_vector_$cpu.txt"
  url=$(attribute "$dir/postgresql_$cpu.txt" postgresql_url)
  sha=$(attribute "$dir/postgresql_$cpu.txt" postgresql_sha256)
  prefix=$(attribute "$dir/postgresql_$cpu.txt" postgresql_strip_prefix)
  [ "$(attribute "$dir/postgresql_without_vector_$cpu.txt" urls)" = "$url" ] ||
    fail "@postgresql_without_vector_$cpu's URL is not @postgresql_$cpu's $url"
  [ "$(attribute "$dir/postgresql_without_vector_$cpu.txt" sha256)" = "$sha" ] ||
    fail "@postgresql_without_vector_$cpu's sha256 is not @postgresql_$cpu's $sha"
  [ "$(attribute "$dir/postgresql_without_vector_$cpu.txt" strip_prefix)" = "$prefix" ] ||
    fail "@postgresql_without_vector_$cpu's prefix is not @postgresql_$cpu's $prefix"
  case $sha in
    *[!0-9a-f]* | "") fail "@postgresql_$cpu's sha256 '$sha' is not hexadecimal"; return 0 ;;
  esac
  [ "${#sha}" -eq 64 ] || fail "@postgresql_$cpu's sha256 '$sha' is not 64 characters"
  # The last character moved one step along 0-9a-f, so exactly one character differs.
  bad=${sha%?}$(tr 0-9a-f 1-9a-f0 <<<"${sha: -1}")
  echo "pinned sha256:              $sha"
  echo "one character changed:      $bad"

  workspace=$(mktemp -d "$RUNNER_TEMP/checksum-control.XXXXXX")
  cp .bazelversion "$workspace/.bazelversion"
  cat > "$workspace/MODULE.bazel" <<EOF
module(name = "checksum_control")

http_archive = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")

# The archive @postgresql_$cpu of the repository's module graph unpacks.
http_archive(
    name = "pinned",
    build_file_content = 'exports_files(["bin/postgres"])',
    sha256 = "$sha",
    strip_prefix = "$prefix",
    urls = ["$url"],
)

# The same archive, its sha256 with the last character changed.
http_archive(
    name = "one_character_changed",
    build_file_content = 'exports_files(["bin/postgres"])',
    sha256 = "$bad",
    strip_prefix = "$prefix",
    urls = ["$url"],
)
EOF
  cp "$workspace/MODULE.bazel" "$dir/MODULE.bazel"

  echo "== bazel fetch of the pinned sha256: passes"
  status=0
  (cd "$workspace" && bazel fetch --lockfile_mode=off --repo=@pinned) > "$dir/pinned.log" 2>&1 || status=$?
  cat "$dir/pinned.log"
  [ "$status" = 0 ] || fail "bazel fetch of @pinned, the pinned sha256, ended $status, not 0"

  echo "== bazel fetch of the changed sha256: fails at the checksum"
  status=0
  (cd "$workspace" && bazel fetch --lockfile_mode=off --repo=@one_character_changed) > "$dir/one_character_changed.log" 2>&1 || status=$?
  cat "$dir/one_character_changed.log"
  [ "$status" != 0 ] || fail "bazel fetch of @one_character_changed passed"
  has "$dir/one_character_changed.log" "Checksum was $sha but wanted $bad"
  (cd "$workspace" && bazel shutdown) || true
}

case $step in
  preflight) preflight ;;
  controls) controls ;;
  cache) cache ;;
  checksum) checksum ;;
  *)
    echo "$usage" >&2
    exit 2
    ;;
esac

if [ "$failures" -gt 0 ]; then
  echo "::error::controls.sh $step: $failures check(s) failed"
  exit 1
fi
echo "controls.sh $step: every check holds"
