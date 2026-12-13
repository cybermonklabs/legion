#!/usr/bin/env bash
# Tests for .github/scripts/ci-leg.sh, the steps of one leg of a test job of ci.yaml:
#   - a valid empty part passes and runs no Bazel command, and an empty part whose validation left
#     no record fails, so a validated empty part is told apart from missing selection evidence;
#   - a missing, malformed or incomplete manifest, a manifest of another run or another head, or
#     of a later attempt, or with no attempt number, one with no entry for the leg or a malformed
#     one, an entry that differs from the part file, a missing part file, a daily set outside the
#     part, a missing or malformed change base, the no-base fact CI_COMPARISON_KIND=none in a run of
#     Actions, and a non-empty part whose ordinary run left no BEP each fail, naming the reason;
#   - the no-base fact outside Actions: exported to Bazel in place of LEGION_BASE_SHA, which it
#     unsets, with origin/main left as it is; and with a base, no CI_COMPARISON_KIND reaches Bazel;
#   - a failed-only re-run: a leg of attempt 2 takes the selection targets wrote on attempt 1 of
#     the same run and head, runs its part and passes, and an empty part of attempt 1's selection
#     passes as a validated empty part;
#   - the service step's runtime.bazelrc: its lines, its further lines and their refusals, its
#     freeze and its recorded SHA-256;
#   - the ordinary run's command line, the fuzz and property variables, the change base
#     (LEGION_BASE_SHA) and the event reaching Bazel's client environment, a failed run recorded
#     while the step succeeds, and a fresh dispatch;
#   - the leg verdict reads the reader's judgment, not its exit status: the FLAKY control, Bazel's
#     captured flaky shape (attempt 1 FAILED, attempt 2 PASSED, overallStatus FLAKY, Bazel's exit
#     SUCCESS), fails it;
#   - the scheduled daily pair: one fresh run and one comparator call over the whole set, an empty
#     set's record, a refused changed runtime.bazelrc, a comparator difference, and a pair owed and
#     never run;
#   - validate's change base in the checkout: origin/main pointed at base.txt's commit, which
#     edited-migrations-base.sh fetched, and a checkout whose base differs, or a fetch that fails,
#     refused by name;
#   - prepare's publication of @bun_checkout; its `go mod download` in tools for a part under
#     //tools and for no other; its list of the part's Go tests, a go_test and a wrapper whose data
#     holds a ci-inner go_test, never a shell harness or the inner; its second Postgres, started
#     where a test of the part inherits DISPATCH_PG_STAT_DATABASE_URL and not otherwise, refused
#     when a setting is not the one asked for, and added to the service step's services; its smoke
#     images, built where a test of the part inherits ENVOY_SMOKE_IMAGE or
#     ENVOY_SMOKE_HELD_PORT_IMAGE and not otherwise, the held-port image on the listener image, a
#     failed build refused by name, and each variable passed to the ordinary run; natsd and the
#     listener, built once where a test of the part inherits LEGION_ENVOY_STACK_BIN and not
#     otherwise, a failed build refused by name, and the directory exported to the ordinary run,
#     never written to runtime.bazelrc; gh_read_test's
#     real Runner.Worker case, run where the part holds that target and not otherwise, a failure
#     refused by name; the PostgreSQL 18 client, installed where the part holds api_group2_test and
#     not otherwise, a failed install refused by name; HEAD's history, fetched once, with origin/main
#     left alone, where a target of the part links the contract order or the part holds the worker
#     image's target, and not otherwise, a failed fetch refused by name; the contract-order stamp,
#     where a target of the part links it and not otherwise, its two options in the frozen
#     runtime.bazelrc; and the usage errors.
#
# Bazel, Docker, Git and Go are stand-ins, written below, on PATH ahead of everything else; jq,
# sha256sum and the rest are the machine's. The checkout the script runs in is written here under
# $TMPDIR (mktemp -d honours it): ci-leg.sh and the three scripts it runs (leg-evidence.sh,
# edited-migrations-base.sh and the fetch-depth-if-shallow.sh that one runs) beside a ci.yaml,
# ci-images.yaml and ci-tools.yaml of fixed text, a tools directory and a packages/envoy directory;
# gh-read.test.sh and install-postgresql-client.sh there are stand-ins too.
# The stand-in answers `bazel-cache verdict` with the real reader when the harness has one: the
# harness_test target passes the built //tools/bazelci/cmd/bazel-cache in CI_LEG_TEST_BAZEL_CACHE,
# so under Bazel the FLAKY control is the real reader's judgment of the captured shape. Run directly,
# it answers with the judgments that reader gives the two captured shapes, cold and flaky
# (tools/bazelci/testdata/bazel/<shape>/bep.json), as verdict_test.go's captured cases state them.
#
# Run from anywhere: .github/scripts/ci-leg.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
shapes="$script_dir/../../tools/bazelci/testdata/bazel"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

# has <text> <line>: true when the text holds the line whole.
has() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }
# count <text> <fixed string>: the lines that hold it.
count() { grep -cF -- "$2" <<<"$1" || true; }

head_sha=0123456789abcdef0123456789abcdef01234567
base_sha=89abcdef0123456789abcdef0123456789abcdef
root="$work/root"
mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/tools" "$root/packages/envoy"
cp "$script_dir/ci-leg.sh" "$script_dir/leg-evidence.sh" "$script_dir/edited-migrations-base.sh" \
  "$script_dir/fetch-depth-if-shallow.sh" "$root/.github/scripts/"
printf 'name: CI\n' > "$root/.github/workflows/ci.yaml"
printf 'images: {}\n' > "$root/.github/ci-images.yaml"
printf 'tools: {}\n' > "$root/.github/ci-tools.yaml"

reader=
if [ -n "${CI_LEG_TEST_BAZEL_CACHE:-}" ]; then
  reader="$script_dir/../../$CI_LEG_TEST_BAZEL_CACHE"
  [ -x "$reader" ] || { echo "ci-leg.test.sh: CI_LEG_TEST_BAZEL_CACHE names no program: $reader" >&2; exit 1; }
  echo "bazel-cache verdict: the real reader, $CI_LEG_TEST_BAZEL_CACHE"
else
  echo "bazel-cache verdict: the reader's judgments of the captured cold and flaky shapes"
fi

# The judgments `bazel-cache verdict --command test` gives the captured shapes, by their
# BuildStarted uuid: cold's tests pass (verdict_test.go, "captured complete pass"); flaky's failed
# first attempt stays a failure (verdict_test.go, "captured flaky attempt never retries to green":
# FAIL, complete, "attempt 1 reports FAILED").
mkdir -p "$work/verdicts" "$work/bin"
cold_uuid=$(jq -r 'select(.started) | .started.uuid' "$shapes/cold/bep.json")
flaky_uuid=$(jq -r 'select(.started) | .started.uuid' "$shapes/flaky/bep.json")
cat > "$work/verdicts/$cold_uuid.json" <<'JSON'
{"outcome":"PASS","complete":true,"reasons":[],"targets":[{"label":"//:pass_test","outcome":"PASS","complete":true,"reasons":[],"configurations":[{"configuration":"c5c171101b26aaaa46afb6c1101587724450fc2447cb97ced43593e790c16a43","outcome":"PASS","complete":true,"reasons":[]}]},{"label":"//:reports_test","outcome":"PASS","complete":true,"reasons":[],"configurations":[{"configuration":"c5c171101b26aaaa46afb6c1101587724450fc2447cb97ced43593e790c16a43","outcome":"PASS","complete":true,"reasons":[]}]}]}
JSON
cat > "$work/verdicts/$flaky_uuid.json" <<'JSON'
{"outcome":"FAIL","complete":true,"reasons":[],"targets":[{"label":"//:flaky_test","outcome":"FAIL","complete":true,"reasons":[],"configurations":[{"configuration":"15645e102c68920be8875ce56059a0a8c2431a56f69c7760459feb147ac748a7","outcome":"FAIL","complete":true,"reasons":["TestResult run 1 shard 1 attempt 1 check action exited 1","TestResult run 1 shard 1 attempt 1 reports FAILED","TestSummary reports FLAKY"]}]}]}
JSON

# The stand-in Bazel. It logs each call's arguments to $STUB_LOG, one line each, and after a test
# command the fuzz and property variables, LEGION_BASE_SHA, GITHUB_EVENT_NAME and CI_COMPARISON_KIND of its environment
# on one line, its two image variables on the next, and LEGION_ENVOY_STACK_BIN on a third, and
# answers:
#   test  copies $STUB_ORDINARY_BEP or $STUB_FRESH_BEP, chosen by the directory of
#         --build_event_json_file, to that file when set, and exits $STUB_ORDINARY_EXIT or
#         $STUB_FRESH_EXIT (0 by default); with no BEP file, an image build of prepare's, it exits
#         1 when its target is $STUB_FAILING_BUILD and 0 otherwise;
#   run //tools/bazelci/cmd/runtime-inputs -- services ... --bazelrc PATH
#         writes the two service identities to PATH as runtime-inputs does;
#   run //bazel/tools:publish_bun_checkout   prints that it published;
#   run //tools/bazelci/cmd/bazel-cache -- verdict ... BEP
#         runs $STUB_READER where the harness has the real reader, else prints
#         $STUB_VERDICTS/<the BEP's BuildStarted uuid>.json;
#   run //tools/bazelci/cmd/bazel-cache -- daily ...
#         prints `same <label>` for each --target and exits $STUB_DAILY_EXIT (0 by default);
#   query --query_file=FILE --output=label
#         logs the query and answers from the `<word> <label> [<answer>]` lines of
#         $STUB_INHERITS: for each line whose word the query asks about (`\b<word>\b`) and whose
#         label the query's set names, it prints the answer, the label where the line gives none.
#         A word is a variable the tests inherit, or STABLE_DAEMON_CONTRACT_ORDER, whose answer
#         is the target that links it (a wrapper's inner);
#   query --query_file=FILE --output=streamed_jsonproto ...
#         logs the query and prints $STUB_GRAPH, the rules as Bazel prints them, where set.
cat > "$work/bin/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_LOG"
while [ "$#" -gt 0 ] && [ "${1#--}" != "$1" ]; do shift; done
command=$1
shift
case "$command" in
  test)
    bep=
    for argument in "$@"; do
      case "$argument" in --build_event_json_file=*) bep=${argument#*=} ;; esac
    done
    printf 'env LEGION_RUN_FUZZ_ITERS=%s LEGION_KEPT_PROPERTY_RUNS=%s LEGION_BASE_SHA=%s GITHUB_EVENT_NAME=%s CI_COMPARISON_KIND=%s\n' \
      "${LEGION_RUN_FUZZ_ITERS-unset}" "${LEGION_KEPT_PROPERTY_RUNS-unset}" "${LEGION_BASE_SHA-unset}" \
      "${GITHUB_EVENT_NAME-unset}" "${CI_COMPARISON_KIND-unset}" >> "$STUB_LOG"
    printf 'images ENVOY_SMOKE_IMAGE=%s ENVOY_SMOKE_HELD_PORT_IMAGE=%s\n' \
      "${ENVOY_SMOKE_IMAGE-unset}" "${ENVOY_SMOKE_HELD_PORT_IMAGE-unset}" >> "$STUB_LOG"
    printf 'stack LEGION_ENVOY_STACK_BIN=%s\n' "${LEGION_ENVOY_STACK_BIN-unset}" >> "$STUB_LOG"
    case "$bep" in
      */ordinary/bep.json) source=${STUB_ORDINARY_BEP:-} status=${STUB_ORDINARY_EXIT:-0} ;;
      */fresh/bep.json) source=${STUB_FRESH_BEP:-} status=${STUB_FRESH_EXIT:-0} ;;
      '')
        if [ "${!#}" = "${STUB_FAILING_BUILD:-}" ]; then
          echo "stand-in bazel: the build of ${!#} failed" >&2
          exit 1
        fi
        exit 0
        ;;
      *) echo "stand-in bazel: a test whose BEP file is no leg's" >&2; exit 2 ;;
    esac
    [ -z "$source" ] || cp "$source" "$bep"
    exit "$status"
    ;;
  run)
    target=
    while [ "$#" -gt 0 ]; do
      case "$1" in
        --) shift; break ;;
        --*) shift ;;
        *) target=$1; shift ;;
      esac
    done
    case "$target" in
      //tools/bazelci/cmd/runtime-inputs)
        rc=
        while [ "$#" -gt 0 ]; do
          [ "$1" != --bazelrc ] || rc=$2
          shift
        done
        printf 'test:ci --test_env=LEGION_SERVICE_IMAGES=v1:sha256:%064d\ntest:ci --test_env=LEGION_SERVICE_SETTINGS=v1:sha256:%064d\n' 1 2 > "$rc"
        ;;
      //bazel/tools:publish_bun_checkout)
        echo "stand-in bazel: published @bun_checkout"
        exit "${STUB_BUN_CHECKOUT_EXIT:-0}"
        ;;
      //tools/bazelci/cmd/bazel-cache)
        case "$1" in
          verdict)
            [ -z "${STUB_READER:-}" ] || exec "$STUB_READER" "$@"
            uuid=$(jq -r 'select(.started) | .started.uuid' "${!#}")
            cat "$STUB_VERDICTS/$uuid.json"
            ;;
          daily)
            while [ "$#" -gt 0 ]; do
              [ "$1" != --target ] || echo "same $2"
              shift
            done
            exit "${STUB_DAILY_EXIT:-0}"
            ;;
          *) echo "stand-in bazel: no answer for bazel-cache $1" >&2; exit 2 ;;
        esac
        ;;
      *) echo "stand-in bazel: no answer for run $target" >&2; exit 2 ;;
    esac
    ;;
  query)
    file=
    for argument in "$@"; do
      case "$argument" in --query_file=*) file=${argument#*=} ;; esac
    done
    query=$(< "$file")
    printf 'query %s\n' "$query" >> "$STUB_LOG"
    case " $* " in
      *" --output=streamed_jsonproto "*)
        [ -z "${STUB_GRAPH:-}" ] || cat "$STUB_GRAPH"
        exit 0
        ;;
    esac
    while read -r word label answer; do
      case "$query" in
        *"\\b$word\\b"*) if grep -qF "\"$label\"" <<<"$query"; then echo "${answer:-$label}"; fi ;;
      esac
    done <<<"${STUB_INHERITS:-}"
    ;;
  build)
    [ "${STUB_RUNTIME_BUILD_EXIT:-0}" -eq 0 ] || exit "$STUB_RUNTIME_BUILD_EXIT"
    mkdir -p "$RUNNER_TEMP/runtime-build/bin"
    cat > "$RUNNER_TEMP/runtime-build/bin/runtime-inputs" <<'HELPER'
#!/usr/bin/env bash
[ "$*" = runner ] || exit 2
printf 'LEGION_RUNNER_TOOLS=fixture-runner\nLEGION_SERVICE_IMAGES=fixture-images\nLEGION_SERVICE_SETTINGS=fixture-settings\n'
HELPER
    chmod +x "$RUNNER_TEMP/runtime-build/bin/runtime-inputs"
    ;;
  cquery) printf 'bin/runtime-inputs\n' ;;
  info) printf '%s/runtime-build\n' "$RUNNER_TEMP" ;;
  *) echo "stand-in bazel: no answer for $command" >&2; exit 2 ;;
esac
STUB
# The stand-in Docker: logs each call to $STUB_DOCKER_LOG and answers the second Postgres's start,
# its readiness and its two settings, shared_preload_libraries from $STUB_PRELOAD where set.
cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_DOCKER_LOG"
case "$*" in
  "run -d --name pg-stat-statements "*) echo 0123456789ab ;;
  "exec pg-stat-statements pg_isready "*) ;;
  *"show shared_preload_libraries") echo "${STUB_PRELOAD:-pg_stat_statements,pg_textsearch}" ;;
  *"show pg_textsearch.compress_segments") echo off ;;
  *) echo "stand-in docker: no answer for $*" >&2; exit 2 ;;
esac
STUB
# The stand-in Git: logs each call to $STUB_GIT_LOG and answers what edited-migrations-base.sh asks
# on a pull_request or schedule event (a shallow checkout, its fetch, which exits
# $STUB_GIT_FETCH_EXIT, and HEAD's first parent, $STUB_FIRST_PARENT), ci-leg.sh's update-ref, and
# prepare's fetch of HEAD's history, which exits $STUB_GIT_FETCH_EXIT too.
cat > "$work/bin/git" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_GIT_LOG"
case "$*" in
  "rev-parse --is-shallow-repository") echo true ;;
  "fetch "*) exit "${STUB_GIT_FETCH_EXIT:-0}" ;;
  "rev-parse HEAD^1") echo "$STUB_FIRST_PARENT" ;;
  "rev-parse HEAD") echo "$STUB_HEAD" ;;
  "update-ref refs/remotes/origin/main "*) ;;
  *) echo "stand-in git: no answer for $*" >&2; exit 2 ;;
esac
STUB
# The stand-in Go: logs the directory it runs in, by its name, and its arguments to $STUB_GO_LOG,
# and exits $STUB_GO_BUILD_EXIT (0 by default) for a build.
cat > "$work/bin/go" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s %s\n' "$(basename "$PWD")" "$*" >> "$STUB_GO_LOG"
if [ "$1" = build ]; then
  exit "${STUB_GO_BUILD_EXIT:-0}"
fi
if [ "$1" = env ]; then
  [ "${STUB_GO_ENV_EXIT:-0}" -eq 0 ] || exit "$STUB_GO_ENV_EXIT"
  case "$2" in
    GOCACHE) printf '%s/go-cache\n' "$RUNNER_TEMP" ;;
    GOMODCACHE) printf '%s/go-mod-cache\n' "$RUNNER_TEMP" ;;
    GOROOT) printf '%s/go-root\n' "$RUNNER_TEMP" ;;
    *) exit 2 ;;
  esac
fi
STUB
chmod +x "$work/bin/bazel" "$work/bin/docker" "$work/bin/git" "$work/bin/go"
# The stand-ins for the two scripts beside ci-leg.sh that prepare runs: gh-read.test.sh
# (--runner-worker) and install-postgresql-client.sh. Each logs its name and arguments to
# $STUB_SCRIPT_LOG, one line, and exits 1 when its name is $STUB_FAILING_SCRIPT, else 0.
for name in gh-read.test.sh install-postgresql-client.sh; do
  cat > "$root/.github/scripts/$name" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$(basename "$0")${*:+ $*}" >> "$STUB_SCRIPT_LOG"
if [ "$(basename "$0")" = "${STUB_FAILING_SCRIPT:-}" ]; then
  echo "stand-in $(basename "$0"): failed" >&2
  exit 1
fi
STUB
done

# new_case <what it tests>: a fresh runner temporary directory, $temp, holding the targets
# artifact's directory, a pull-request event, and no stand-in setting left from the case before.
new_case() {
  echo "case: $1"
  temp=$(mktemp -d "$work/temp.XXXXXX")
  mkdir -p "$temp/ci-targets/parts"
  unset STUB_ORDINARY_BEP STUB_FRESH_BEP STUB_ORDINARY_EXIT STUB_FRESH_EXIT STUB_DAILY_EXIT \
    STUB_INHERITS STUB_GRAPH STUB_FAILING_BUILD STUB_FAILING_SCRIPT STUB_PRELOAD STUB_GIT_FETCH_EXIT CI_LEG_FRESH \
    STUB_GO_BUILD_EXIT STUB_GO_ENV_EXIT STUB_BUN_CHECKOUT_EXIT STUB_RUNTIME_BUILD_EXIT CI_LEG_SERVICES_JSON \
    LEGION_RUN_FUZZ_ITERS LEGION_KEPT_PROPERTY_RUNS
  event=pull_request
  ref=refs/pull/7/merge
  first_parent=$base_sha
  actions=true
}

# select_leg <job> <leg> <labels JSON> [<daily JSON>] [<jq edit of the manifest>]: the targets
# artifact of this run: selection.json, with that leg's entry and an empty leg 9 of the same job,
# the leg's part file, its labels one a line, and base.txt.
select_leg() {
  local job=$1 leg=$2 labels=$3 daily=${4:-[]} edit=${5:-.}
  local route=pull_request
  [ "$event" != schedule ] || route=full
  jq -n --arg head "$head_sha" --arg job "$job" --arg leg "$leg" --arg route "$route" --argjson labels "$labels" --argjson daily "$daily" '
    {run_id: "4711", run_attempt: "2", head_sha: $head, route: $route, complete: true,
     legs: {($job): {
       ($leg): {labels: $labels, bun_checkout: false, playwright: false, machine_watch: false, daily: $daily},
       "9": {labels: [], bun_checkout: false, playwright: false, machine_watch: false, daily: []}}}}' |
    jq "$edit" > "$temp/ci-targets/selection.json"
  jq -r '.[]' <<<"$labels" > "$temp/ci-targets/parts/$job-$leg.txt"
  printf '%s\n' "$base_sha" > "$temp/ci-targets/base.txt"
}

# leg <argument>...: runs ci-leg.sh as run 4711 attempt 2 of $head_sha, with the stand-ins and no
# image or stack variable but what the script exports; stdout in $out, stderr in $err, exit status
# in $status, and the calls so far of Bazel in $calls, of Docker in $docker_calls, of Git in
# $git_calls, of Go in $go_calls and of the two stand-in scripts in $script_calls.
leg() {
  status=0
  out=$(env -u ENVOY_SMOKE_IMAGE -u ENVOY_SMOKE_HELD_PORT_IMAGE -u LEGION_ENVOY_STACK_BIN RUNNER_TEMP="$temp" GITHUB_RUN_ID=4711 \
    GITHUB_RUN_ATTEMPT=2 GITHUB_SHA="$head_sha" GITHUB_EVENT_NAME="$event" GITHUB_REF="$ref" \
    GITHUB_ENV="$temp/github-env" GITHUB_ACTIONS="$actions" \
    PATH="$work/bin:$PATH" STUB_LOG="$temp/bazel.log" STUB_DOCKER_LOG="$temp/docker.log" \
    STUB_GIT_LOG="$temp/git.log" STUB_GO_LOG="$temp/go.log" STUB_SCRIPT_LOG="$temp/scripts.log" \
    STUB_FIRST_PARENT="$first_parent" STUB_VERDICTS="$work/verdicts" STUB_READER="$reader" \
    bash "$root/.github/scripts/ci-leg.sh" "$@" 2> "$work/err") || status=$?
  err=$(< "$work/err")
  calls=$(cat "$temp/bazel.log" 2> /dev/null || true)
  docker_calls=$(cat "$temp/docker.log" 2> /dev/null || true)
  git_calls=$(cat "$temp/git.log" 2> /dev/null || true)
  go_calls=$(cat "$temp/go.log" 2> /dev/null || true)
  script_calls=$(cat "$temp/scripts.log" 2> /dev/null || true)
}

manifest_sha() {
  local sum
  sum=$(sha256sum < "$temp/ci-targets/selection.json")
  echo "${sum%% *}"
}

# ------------------------------------------------------------------------------- the empty part

new_case "a valid empty part passes on a scheduled main run, and no step of it runs Bazel"
event=schedule ref=refs/heads/main
select_leg test-x86_64 2 '[]'
check "the part file is empty" "$(is "$(wc -c < "$temp/ci-targets/parts/test-x86_64-2.txt" | tr -d ' ')" 0)"
leg validate test-x86_64 2
check "validate exits 0" "$(is "$status" 0)"
check "leg/empty-part holds the manifest's SHA-256" "$(is "$(cat "$temp/leg/empty-part")" "$(manifest_sha)")"
check "says the part is a validated empty part" "$(contains "$out" "a validated empty part")"
for step in prepare service ordinary daily; do
  leg "$step" test-x86_64 2
  check "$step exits 0" "$(is "$status" 0)"
  check "$step runs nothing" "$(contains "$out" "a validated empty part, so $step runs nothing")"
done
leg verdict test-x86_64 2
check "verdict exits 0" "$(is "$status" 0)"
check "verdict passes it as a validated empty part" "$(contains "$out" "PASS, a validated empty part")"
check "no step ran Bazel, so no verdict reader read an empty requested set" "$(is "$calls" "")"
check "no runtime.bazelrc" "$(is "$(test -e "$temp/runtime.bazelrc" && echo yes || echo no)" no)"

new_case "an empty part whose validation left no record fails the verdict"
select_leg test-browser 1 '[]'
leg verdict test-browser 1
check "exits 1" "$(is "$status" 1)"
check "names the missing record" "$(contains "$err" "an empty part with no record of its validation")"
leg validate test-browser 1
select_leg test-browser 1 '[]' '[]' '.route = "full"'
leg verdict test-browser 1
check "a record of another manifest fails too" "$(is "$status" 1)"

# ------------------------------------------------------------------------- refusals, by name

# refused <what> <the reason's text>: validate and verdict over $temp's artifact both exit 1 naming
# the reason, and neither records an empty part.
refused() {
  local step
  for step in validate verdict; do
    leg "$step" test-arm64 1
    check "$1: $step exits 1" "$(is "$status" 1)"
    check "$1: $step names it" "$(contains "$err" "$2")"
  done
  check "$1: no empty part is recorded" "$(is "$(test -e "$temp/leg/empty-part" && echo yes || echo no)" no)"
}

new_case "a missing manifest fails by name"
refused "missing" "no selection manifest: $temp/ci-targets/selection.json is missing"

new_case "a malformed manifest fails by name"
select_leg test-arm64 1 '[]'
printf '{"run_id": "4711",' > "$temp/ci-targets/selection.json"
refused "cut-off JSON" "malformed selection manifest: $temp/ci-targets/selection.json is not JSON"
printf '[]\n' > "$temp/ci-targets/selection.json"
refused "a JSON array" "malformed selection manifest: $temp/ci-targets/selection.json holds 1 JSON value(s), the first array, not one JSON object"
: > "$temp/ci-targets/selection.json"
refused "an empty file" "holds 0 JSON value(s)"

new_case "an incomplete manifest fails by name"
select_leg test-arm64 1 '[]' '[]' '.complete = false'
refused "complete false" "incomplete selection manifest: $temp/ci-targets/selection.json has complete false, not true"
select_leg test-arm64 1 '[]' '[]' 'del(.complete)'
refused "no complete" "has complete null, not true"

new_case "a manifest of another run, another head or a later attempt fails by name"
select_leg test-arm64 1 '[]' '[]' '.run_id = "4712"'
refused "another run" "selection manifest of another run: its run_id is 4712, and this leg's is 4711"
select_leg test-arm64 1 '[]' '[]' '.head_sha = "ffffffffffffffffffffffffffffffffffffffff"'
refused "another head" "selection manifest of another head: its head_sha is ffffffffffffffffffffffffffffffffffffffff, and this leg's is $head_sha"
select_leg test-arm64 1 '[]' '[]' '.run_attempt = "3"'
refused "a later attempt" "selection manifest of a later attempt: its run_attempt is 3, and this leg's is 2"
select_leg test-arm64 1 '[]' '[]' '.run_attempt = 3'
refused "a later attempt written as a number" "selection manifest of a later attempt: its run_attempt is 3, and this leg's is 2"
select_leg test-arm64 1 '[]' '[]' '.run_attempt = "10"'
refused "a later attempt with more digits, which a comparison of text would put first" \
  "selection manifest of a later attempt: its run_attempt is 10, and this leg's is 2"
select_leg test-arm64 1 '[]' '[]' 'del(.run_attempt)'
refused "no attempt" "malformed selection manifest: $temp/ci-targets/selection.json has run_attempt (null), not an attempt number"
select_leg test-arm64 1 '[]' '[]' '.run_attempt = "0"'
refused "attempt 0" "malformed selection manifest: $temp/ci-targets/selection.json has run_attempt 0, not an attempt number"

# A re-run of the run's failed jobs runs the failed legs again and not targets, which succeeded:
# the legs of attempt 2 download the ci-targets artifact targets uploaded on attempt 1.
new_case "a failed-only re-run: a leg of attempt 2 takes attempt 1's selection of the same run and head, runs and passes"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.run_attempt = "1"'
leg validate test-arm64 1
check "validate exits 0" "$(is "$status" 0)"
check "validate lists the part" "$(has "$out" "  //:pass_test")"
check "points origin/main at base.txt's commit" "$(contains "$out" "origin/main is the change base $base_sha")"
leg service test-arm64 1
check "service exits 0" "$(is "$status" 0)"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "ordinary exits 0" "$(is "$status" 0)"
check "runs bazel test over attempt 1's part" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc test --config=ci --build_event_json_file=$temp/leg/ordinary/bep.json --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --target_pattern_file=$temp/ci-targets/parts/test-arm64-1.txt")"
leg evidence test-arm64 1 ordinary
check "evidence exits 0" "$(is "$status" 0)"
leg verdict test-arm64 1
check "verdict exits 0" "$(is "$status" 0)"
check "verdict passes it" "$(contains "$out" "PASS, every label of its part PASS and complete")"

new_case "a failed-only re-run: an empty part of attempt 1's selection is a validated empty part"
select_leg test-x86_64 2 '[]' '[]' '.run_attempt = 1'
leg validate test-x86_64 2
check "validate exits 0" "$(is "$status" 0)"
check "leg/empty-part holds the manifest's SHA-256" "$(is "$(cat "$temp/leg/empty-part")" "$(manifest_sha)")"
leg verdict test-x86_64 2
check "verdict exits 0" "$(is "$status" 0)"
check "verdict passes it as a validated empty part" "$(contains "$out" "PASS, a validated empty part")"
check "no step ran Bazel" "$(is "$calls" "")"

new_case "a manifest with no entry for the leg fails by name"
select_leg test-arm64 3 '[]'
cp "$temp/ci-targets/parts/test-arm64-3.txt" "$temp/ci-targets/parts/test-arm64-1.txt"
refused "another leg's entry" "no entry for test-arm64 leg 1 in the selection manifest"
select_leg test-x86_64 1 '[]'
refused "another job's entry" "no entry for test-arm64 leg 1 in the selection manifest"

new_case "a malformed entry fails by name"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = "yes"'
refused "a string for a boolean" "malformed entry for test-arm64 leg 1 in the selection manifest"

new_case "an entry that differs from the part file fails by name"
select_leg test-arm64 1 '["//:pass_test", "//:reports_test"]'
printf '//:pass_test\n' > "$temp/ci-targets/parts/test-arm64-1.txt"
refused "a label short" "the selection manifest's entry for test-arm64 leg 1 differs from its part file $temp/ci-targets/parts/test-arm64-1.txt"
printf '//:reports_test\n//:pass_test\n' > "$temp/ci-targets/parts/test-arm64-1.txt"
refused "another order" "differs from its part file"
select_leg test-arm64 1 '[]'
printf '//:pass_test\n' > "$temp/ci-targets/parts/test-arm64-1.txt"
refused "an empty entry beside a non-empty part" "differs from its part file"
rm "$temp/ci-targets/parts/test-arm64-1.txt"
refused "no part file" "no part file: $temp/ci-targets/parts/test-arm64-1.txt is missing"

new_case "a daily set outside the part fails by name"
select_leg test-arm64 1 '["//:pass_test"]' '["//:other_test"]'
refused "a stray daily label" "the daily set of test-arm64 leg 1 names labels its part does not hold: //:other_test"
select_leg test-arm64 1 '["//:pass_test"]' '["//:pass_test", "//:pass_test"]'
refused "a daily label twice" "the daily set of test-arm64 leg 1 names a label twice"

new_case "a missing or malformed change base fails by name"
select_leg test-arm64 1 '[]'
rm "$temp/ci-targets/base.txt"
refused "no base.txt" "no change base: $temp/ci-targets/base.txt is missing"
printf 'main\n' > "$temp/ci-targets/base.txt"
refused "a branch name for a commit" "malformed change base: $temp/ci-targets/base.txt holds \"main\", not one 40-hex commit id"
: > "$temp/ci-targets/base.txt"
refused "an empty base.txt" "malformed change base: $temp/ci-targets/base.txt holds \"\""
printf 'CI_COMPARISON_KIND=none\n' > "$temp/ci-targets/base.txt"
refused "the no-base fact in Actions" "$temp/ci-targets/base.txt holds the no-base fact CI_COMPARISON_KIND=none, and a run of ci.yaml always has its base"

new_case "outside Actions, the no-base fact reaches Bazel in place of LEGION_BASE_SHA, and origin/main stays"
actions=false
select_leg test-arm64 1 '["//:pass_test"]'
printf 'CI_COMPARISON_KIND=none\n' > "$temp/ci-targets/base.txt"
leg validate test-arm64 1
check "validate exits 0" "$(is "$status" 0)"
check "says the run has no base" "$(contains "$out" "no change base (CI_COMPARISON_KIND=none), so origin/main stays as it is")"
check "fetches no base and does not move origin/main" "$(is "$git_calls" "")"
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json" LEGION_BASE_SHA=$base_sha
leg ordinary test-arm64 1
unset LEGION_BASE_SHA
check "Bazel's client environment holds the no-base fact and no LEGION_BASE_SHA, though the caller's had one" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=2000 LEGION_KEPT_PROPERTY_RUNS=8 LEGION_BASE_SHA=unset GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=none")"

new_case "with a base, Bazel's client environment holds no CI_COMPARISON_KIND, though the caller's had one"
select_leg test-arm64 1 '["//:pass_test"]'
export CI_COMPARISON_KIND=none
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
unset CI_COMPARISON_KIND
check "ordinary exits 0" "$(is "$status" 0)"
check "the base reaches Bazel and the no-base fact does not" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=2000 LEGION_KEPT_PROPERTY_RUNS=8 LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=unset")"

# ------------------------------------------------------------------------ the base in the checkout

new_case "validate fetches the change base and points origin/main at it"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "edited-migrations-base.sh fetches HEAD's parents, and origin/main is set to base.txt's commit" \
  "$(is "$git_calls" "rev-parse --is-shallow-repository
fetch --depth=2 --no-tags origin $head_sha
rev-parse HEAD^1
update-ref refs/remotes/origin/main $base_sha")"
check "says so" "$(contains "$out" "origin/main is the change base $base_sha")"

new_case "a checkout whose change base is not base.txt's fails validate by name, before an empty part's record"
select_leg test-browser 2 '[]'
first_parent=ffffffffffffffffffffffffffffffffffffffff
leg validate test-browser 2
check "exits 1" "$(is "$status" 1)"
check "names both commits" \
  "$(contains "$err" "the checkout's change base is ffffffffffffffffffffffffffffffffffffffff, and the targets job's base.txt names $base_sha")"
check "does not move origin/main" "$(is "$(count "$git_calls" "update-ref")" 0)"
check "records no empty part" "$(is "$(test -e "$temp/leg/empty-part" && echo yes || echo no)" no)"

new_case "a fetch of the change base that fails fails validate by name"
select_leg test-arm64 1 '["//:pass_test"]'
export STUB_GIT_FETCH_EXIT=128
leg validate test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "edited-migrations-base.sh --require-ancestor failed, so the checkout does not hold the change base $base_sha")"
check "does not move origin/main" "$(is "$(count "$git_calls" "update-ref")" 0)"

new_case "a non-empty part whose ordinary run left no BEP fails by name"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
check "validate exits 0" "$(is "$status" 0)"
check "validate lists the part" "$(has "$out" "  //:pass_test")"
leg service test-arm64 1
leg ordinary test-arm64 1
check "the ordinary step still exits 0" "$(is "$status" 0)"
leg verdict test-arm64 1
check "verdict exits 1" "$(is "$status" 1)"
check "names the missing BEP" "$(contains "$err" "a non-empty part whose ordinary run left no BEP: $temp/leg/ordinary/bep.json is missing")"
check "reads no verdict" "$(is "$(count "$calls" "bazel-cache -- verdict")" 0)"

# --------------------------------------------------------------------------------- the service

new_case "the service step writes runtime.bazelrc once, with every identity, and freezes it"
select_leg test-arm64 1 '["//:pass_test"]'
mkdir -p "$temp/runtime.bazelrc.d"
printf 'test:ci --test_env=LEGION_ID_ARCHIVE=v1:sha256:abc\n\n' > "$temp/runtime.bazelrc.d/ids.bazelrc"
export CI_LEG_SERVICES_JSON='{"postgres":{"id":"c0ffee"}}'
leg service test-arm64 1
rc="$temp/runtime.bazelrc"
check "exits 0" "$(is "$status" 0)"
check "runs runtime-inputs services over the job's services into the file" \
  "$(has "$calls" "run --config=ci //tools/bazelci/cmd/runtime-inputs -- services --services-json {\"postgres\":{\"id\":\"c0ffee\"}} --images-json  --settings-json  --bazelrc $rc")"
expected="test:ci --test_env=LEGION_SERVICE_IMAGES=v1:sha256:$(printf '%064d' 1)
test:ci --test_env=LEGION_SERVICE_SETTINGS=v1:sha256:$(printf '%064d' 2)
test:ci --test_env=GOCACHE=/home/runner/.cache/go-build
test:ci --test_env=LEGION_ID_ARCHIVE=v1:sha256:abc"
check "holds actual service identities, fixed GOCACHE and the further collector line" "$(is "$(cat "$rc")" "$expected")"
check "is read-only" "$(is "$(stat -c %a "$rc")" 444)"
sum=$(sha256sum < "$rc")
check "records its SHA-256 in the leg's evidence" "$(is "$(cat "$temp/leg/runtime.bazelrc.sha256")" "${sum%% *}")"
leg service test-arm64 1
check "a second write is refused" "$(is "$status" 1)"
check "names it" "$(contains "$err" "$rc exists already; the service step writes it once")"

new_case "a test-x86_64 leg's runtime.bazelrc has no GOCACHE line"
select_leg test-x86_64 1 '["//:pass_test"]'
leg service test-x86_64 1
check "exits 0" "$(is "$status" 0)"
check "two service identity lines, none of them GOCACHE" "$(is "$(wc -l < "$temp/runtime.bazelrc" | tr -d ' ') $(count "$(cat "$temp/runtime.bazelrc")" GOCACHE)" "2 0")"
check "a services JSON left unset is passed as empty, which runtime-inputs reads as no services" \
  "$(contains "$calls" "services --services-json  --images-json")"

new_case "an unrelated caller comment changes no declared runtime input"
select_leg test-x86_64 1 '["//:pass_test"]'
leg service test-x86_64 1
check "the initial service file is written" "$(is "$status" 0)"
before_comment=$(cat "$temp/runtime.bazelrc")
printf '# A caller comment changes no executable, service or test argument.\n' >> "$root/.github/workflows/ci.yaml"
new_case "the same target and runtime after the caller comment"
select_leg test-x86_64 1 '["//:pass_test"]'
leg service test-x86_64 1
check "the service file after the comment is written" "$(is "$status" 0)"
check "the frozen runtime inputs are identical after an unrelated caller comment" \
  "$(is "$(cat "$temp/runtime.bazelrc")" "$before_comment")"
printf 'name: CI\n' > "$root/.github/workflows/ci.yaml"

# refused_line <what> <line> <the reason's text>: a further line the service step refuses.
refused_line() {
  new_case "the service step refuses a further line: $1"
  select_leg test-arm64 1 '["//:pass_test"]'
  mkdir -p "$temp/runtime.bazelrc.d"
  printf '%s\n' "$2" > "$temp/runtime.bazelrc.d/extra.bazelrc"
  leg service test-arm64 1
  check "exits 1" "$(is "$status" 1)"
  check "names it" "$(contains "$err" "$3")"
  check "records no SHA-256" "$(is "$(test -e "$temp/leg/runtime.bazelrc.sha256" && echo yes || echo no)" no)"
}
refused_line "not a test:ci line" "build --repo_env=X=1" "runtime.bazelrc.d/extra.bazelrc: \"build --repo_env=X=1\" is no test:ci --<option>=<value> line"
refused_line "the fuzz count" "test:ci --test_env=LEGION_RUN_FUZZ_ITERS=2000" "LEGION_RUN_FUZZ_ITERS"
refused_line "the property count" "test:ci --test_env=LEGION_KEPT_PROPERTY_RUNS=8" "LEGION_KEPT_PROPERTY_RUNS"
refused_line "a name set twice" "test:ci --test_env=GOCACHE=/elsewhere" "runtime.bazelrc would set GOCACHE more than once"

# -------------------------------------------------------------------------- the ordinary run

new_case "the ordinary run reads the frozen file, passes the step's variables, and its verdict passes"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json" LEGION_RUN_FUZZ_ITERS=2000 LEGION_KEPT_PROPERTY_RUNS=8
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "records Bazel's exit status" "$(is "$(cat "$temp/leg/ordinary/status")" 0)"
check "runs bazel test over the part with the frozen file and its BEP in the leg" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc test --config=ci --build_event_json_file=$temp/leg/ordinary/bep.json --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --target_pattern_file=$temp/ci-targets/parts/test-arm64-1.txt")"
check "Bazel's client environment holds the step's fuzz and property values, the change base and the event" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=2000 LEGION_KEPT_PROPERTY_RUNS=8 LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=unset")"
leg evidence test-arm64 1 ordinary
check "evidence exits 0" "$(is "$status" 0)"
check "evidence writes the ordinary run's test-results.jsonl" "$(is "$(wc -l < "$temp/leg/ordinary/test-results.jsonl" | tr -d ' ')" 3)"
leg verdict test-arm64 1
check "verdict exits 0" "$(is "$status" 0)"
check "verdict passes it" "$(contains "$out" "PASS, every label of its part PASS and complete")"
check "verdict asks the reader about exactly the part" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test --requested $temp/ci-targets/parts/test-arm64-1.txt $temp/leg/ordinary/bep.json")"
check "keeps the judgment" "$(is "$(jq -r .outcome "$temp/leg/ordinary/verdict.json")" PASS)"
check "a pull-request run owes no daily pair" "$(is "$(count "$calls" "/fresh/")" 0)"

new_case "a failed ordinary run is recorded and the step succeeds"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
export STUB_ORDINARY_EXIT=3
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "records 3" "$(is "$(cat "$temp/leg/ordinary/status")" 3)"

new_case "a fresh named-job dispatch adds --nocache_test_results, and a value it does not know is refused"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
export CI_LEG_FRESH=true
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "the run takes --nocache_test_results" "$(contains "$calls" "test --config=ci --nocache_test_results --build_event_json_file=")"
export CI_LEG_FRESH=yes
leg ordinary test-arm64 1
check "CI_LEG_FRESH=yes exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "CI_LEG_FRESH is yes; want true, false or empty")"

new_case "the ordinary run refuses a runtime.bazelrc the service step did not freeze"
select_leg test-arm64 1 '["//:pass_test"]'
leg ordinary test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "no frozen runtime.bazelrc: the service step left no $temp/leg/runtime.bazelrc.sha256")"
check "runs no test" "$(is "$(count "$calls" " test ")" 0)"

# --------------------------------------------------------------------------- the FLAKY control

new_case "FLAKY control: a flaky test, whose Bazel run exits SUCCESS, fails the leg verdict"
select_leg test-arm64 2 '["//:flaky_test"]'
leg validate test-arm64 2
leg service test-arm64 2
export STUB_ORDINARY_BEP="$shapes/flaky/bep.json"
leg ordinary test-arm64 2
check "Bazel's exit status is 0" "$(is "$(cat "$temp/leg/ordinary/status")" 0)"
check "the BEP says FLAKY with exit SUCCESS" \
  "$(is "$(jq -r 'select(.id.testSummary) | .testSummary.overallStatus' "$temp/leg/ordinary/bep.json") $(jq -r 'select(.finished) | .finished.exitCode.name' "$temp/leg/ordinary/bep.json")" "FLAKY SUCCESS")"
leg verdict test-arm64 2
check "verdict exits 1" "$(is "$status" 1)"
check "names the run's FAIL" "$(contains "$err" "the ordinary run is FAIL, complete true")"
check "names the flaky test and its failed attempt" "$(contains "$err" "//:flaky_test: FAIL, complete true: .*attempt 1 reports FAILED")"
check "keeps the judgment" "$(is "$(jq -r .outcome "$temp/leg/ordinary/verdict.json")" FAIL)"

# ---------------------------------------------------------------------------- the daily pair

# ready <job> <leg> <labels JSON> <daily JSON>: a scheduled main run's leg through its ordinary
# evidence, the ordinary run's BEP the captured cold shape.
ready() {
  event=schedule ref=refs/heads/main
  select_leg "$1" "$2" "$3" "$4"
  leg validate "$1" "$2"
  leg service "$1" "$2"
  export STUB_ORDINARY_BEP="$shapes/cold/bep.json" STUB_FRESH_BEP="$shapes/cold/bep.json"
  export LEGION_RUN_FUZZ_ITERS='' LEGION_KEPT_PROPERTY_RUNS=''
  leg ordinary "$1" "$2"
  leg evidence "$1" "$2" ordinary
}

new_case "the daily pair: one fresh run and one comparator call over the whole set"
ready test-arm64 1 '["//:pass_test", "//:reports_test"]' '["//:pass_test", "//:reports_test"]'
leg daily test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "writes the set" "$(is "$(cat "$temp/leg/daily/set.txt")" "//:pass_test
//:reports_test")"
check "the fresh run reads the frozen file and no cached result, and writes its own BEP" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc test --config=ci --nocache_test_results --noremote_accept_cached --noremote_upload_local_results --build_event_json_file=$temp/leg/fresh/bep.json --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --target_pattern_file=$temp/leg/daily/set.txt")"
check "one fresh run" "$(is "$(count "$calls" "--build_event_json_file=$temp/leg/fresh/bep.json")" 1)"
check "the fresh run's environment holds the step's empty fuzz and property values, the base and the event" \
  "$(is "$(count "$calls" "env LEGION_RUN_FUZZ_ITERS= LEGION_KEPT_PROPERTY_RUNS= LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=schedule CI_COMPARISON_KIND=unset")" 2)"
check "records the fresh run's status" "$(is "$(cat "$temp/leg/fresh/status")" 0)"
check "keeps the fresh run's evidence" "$(is "$(wc -l < "$temp/leg/fresh/test-results.jsonl" | tr -d ' ')" 3)"
check "one comparator call, a --target for each label of the set" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc run --config=ci //tools/bazelci/cmd/bazel-cache -- daily --cached-bep $temp/leg/ordinary/bep.json --fresh-bep $temp/leg/fresh/bep.json --suite test-arm64-1 --target //:pass_test --target //:reports_test --artifacts $temp/leg/daily")"
check "only one" "$(is "$(count "$calls" "bazel-cache -- daily")" 1)"
check "records the comparator's status and output" \
  "$(is "$(cat "$temp/leg/daily/status") $(count "$(cat "$temp/leg/daily/comparison.txt")" "same //:")" "0 2")"
leg verdict test-arm64 1
check "verdict exits 0" "$(is "$status" 0)"
check "verdict judges the fresh run over the set" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test --requested $temp/leg/daily/set.txt $temp/leg/fresh/bep.json")"

new_case "a comparator difference fails the leg verdict"
ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
export STUB_DAILY_EXIT=1
leg daily test-arm64 1
check "the daily step exits 0" "$(is "$status" 0)"
check "records 1" "$(is "$(cat "$temp/leg/daily/status")" 1)"
leg verdict test-arm64 1
check "verdict exits 1" "$(is "$status" 1)"
check "names the comparator's status" "$(contains "$err" "the daily comparator's status is 1, not 0")"

new_case "an empty daily set writes its record, runs nothing, and owes no comparison"
ready test-x86_64 2 '["//:pass_test"]' '[]'
leg daily test-x86_64 2
check "exits 0" "$(is "$status" 0)"
check "leg/daily/empty names the leg and its part" \
  "$(is "$(jq -c '[.leg, .part, .labels]' "$temp/leg/daily/empty")" "[\"test-x86_64-2\",\"$temp/ci-targets/parts/test-x86_64-2.txt\",[\"//:pass_test\"]]")"
check "no fresh run" "$(is "$(count "$calls" "/fresh/")" 0)"
check "no comparator call" "$(is "$(count "$calls" "bazel-cache -- daily")" 0)"
leg verdict test-x86_64 2
check "verdict exits 0" "$(is "$status" 0)"
check "verdict reads the record as no comparison owed" "$(contains "$out" "no daily comparison owed")"

new_case "the daily step refuses to start on a runtime.bazelrc changed since its freeze"
ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
chmod u+w "$temp/runtime.bazelrc"
printf 'test:ci --test_env=LATE=1\n' >> "$temp/runtime.bazelrc"
leg daily test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the change" "$(contains "$err" "$temp/runtime.bazelrc changed since the service step froze it")"
check "no fresh run" "$(is "$(count "$calls" "/fresh/")" 0)"
leg verdict test-arm64 1
check "verdict exits 1" "$(is "$status" 1)"
check "names the missing pair" "$(contains "$err" "a daily pair is owed and the daily step left neither")"

new_case "a scheduled main run whose daily step never ran fails the leg verdict"
ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
leg verdict test-arm64 1
check "verdict exits 1" "$(is "$status" 1)"
check "names the missing pair" "$(contains "$err" "a daily pair is owed and the daily step left neither $temp/leg/daily/empty nor its set")"

new_case "after a failed ordinary run the pair still runs"
export STUB_ORDINARY_EXIT=1
ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
leg daily test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "the ordinary status is kept" "$(is "$(cat "$temp/leg/ordinary/status")" 1)"
check "the fresh run and the comparator ran" \
  "$(is "$(count "$calls" "--build_event_json_file=$temp/leg/fresh/bep.json") $(count "$calls" "bazel-cache -- daily")" "1 1")"

# ------------------------------------------------------------------------- prepare and usage

pg_stat_test=//packages/envoy/internal/dispatch/api:api_pg_stat_test
smoke_test=//packages/envoy/internal/smoke:smoke_test
held_port_test=//packages/envoy/infra/host:host_pulumilive_test
smoke_tag=legion-envoy-smoke:$head_sha
held_port_tag=legion-envoy-smoke-heldport:$head_sha
merge_order_test=//packages/daemon/internal/api:api_merge_order_test
group2_test=//packages/envoy/internal/dispatch/api:api_group2_test
smoke_role_test=//packages/pi-envoy:smoke_role_takeover
nats_stall_test=//packages/envoy-client:bun_test_nats_stall
stack_bin=envoy-stack-bin
# inherits_all: STUB_INHERITS's lines for each of the four variables prepare asks about, two tests
# for the last, and the contract order, which the merge-order wrapper's inner links.
inherits_all="DISPATCH_PG_STAT_DATABASE_URL $pg_stat_test
ENVOY_SMOKE_IMAGE $smoke_test
ENVOY_SMOKE_HELD_PORT_IMAGE $held_port_test
LEGION_ENVOY_STACK_BIN $smoke_role_test
LEGION_ENVOY_STACK_BIN $nats_stall_test
STABLE_DAEMON_CONTRACT_ORDER $merge_order_test ${merge_order_test}_inner"

new_case "prepare publishes @bun_checkout, and does nothing more for a part that needs none of what it readies"
select_leg test-arm64 1 '["//:pass_test", "//:reports_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "publishes through Bazel, then asks which of the part's tests inherit each variable, which targets link the contract order and which tests are Go tests, and runs no other Bazel command" \
  "$(is "$calls" "run --config=ci //bazel/tools:publish_bun_checkout
query --query_file=$temp/ci-leg-part.query --output=label
query attr(env_inherit, \"\\bDISPATCH_PG_STAT_DATABASE_URL\\b\", set(\"//:pass_test\" \"//:reports_test\"))
query --query_file=$temp/ci-leg-part.query --output=label
query attr(env_inherit, \"\\bENVOY_SMOKE_IMAGE\\b\", set(\"//:pass_test\" \"//:reports_test\"))
query --query_file=$temp/ci-leg-part.query --output=label
query attr(env_inherit, \"\\bENVOY_SMOKE_HELD_PORT_IMAGE\\b\", set(\"//:pass_test\" \"//:reports_test\"))
query --query_file=$temp/ci-leg-part.query --output=label
query attr(env_inherit, \"\\bLEGION_ENVOY_STACK_BIN\\b\", set(\"//:pass_test\" \"//:reports_test\"))
query --query_file=$temp/ci-leg-part.query --output=label
query attr(x_defs, \"\\bSTABLE_DAEMON_CONTRACT_ORDER\\b\", deps(set(\"//:pass_test\" \"//:reports_test\"), 1))
query --query_file=$temp/ci-leg-part.query --output=streamed_jsonproto --noproto:rule_inputs_and_outputs --noproto:locations --proto:output_rule_attrs=data,tags
query let p = set(\"//:pass_test\" \"//:reports_test\") in kind(\"(go|sh)_test rule\", \$p) + attr(tags, \"\\bci-inner\\b\", kind(\"^go_test rule\$\", labels(data, \$p)))")"
check "lists no Go test of a part that holds none" "$(is "$(test -f "$temp/leg/go-tests" && wc -c < "$temp/leg/go-tests" | tr -d ' ')" 0)"
check "runs no Docker command" "$(is "$docker_calls" "")"
check "records no second Postgres" "$(is "$(test -e "$temp/leg/pg-stat-statements" && echo yes || echo no)" no)"
check "records no image" "$(is "$(test -e "$temp/leg/images" && echo yes || echo no)" no)"
check "downloads no Go module for a part with no label under //tools, and builds no Envoy stack" "$(is "$go_calls" "")"
check "records no stack directory, and makes none" \
  "$(is "$(test -e "$temp/leg/envoy-stack" && echo record) $(test -e "$temp/$stack_bin" && echo directory)" " ")"
check "runs neither the Runner.Worker case nor the client's install" "$(is "$script_calls" "")"
check "fetches no history, and writes no stamp option or record" \
  "$(is "$git_calls $(test -e "$temp/runtime.bazelrc.d/stamp.bazelrc" && echo option) $(test -e "$temp/leg/stamp" && echo record)" "  ")"

new_case "prepare lists the part's Go tests: a go_test and a wrapper whose data holds a ci-inner go_test"
select_leg test-arm64 1 '["//pkg:harness_test", "//pkg:plain_test", "//pkg:wrapped_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
# The rules as the query prints them: a plain go_test, a Go wrapper (an sh_test whose data holds its
# inner, a go_test tagged ci-inner and manual), the inner, and a shell harness, an sh_test whose
# data holds no Go test.
rule() {
  jq -nc --arg name "$1" --arg class "$2" --argjson tags "$3" --argjson data "$4" \
    '{type: "RULE", rule: {name: $name, ruleClass: $class, attribute: [
      {name: "tags", stringListValue: $tags}, {name: "data", stringListValue: $data}]}}'
}
{
  rule //pkg:harness_test sh_test '[]' '["//pkg:harness.test.sh", "//bazel/sh:harness.sh"]'
  rule //pkg:plain_test go_test '[]' '["//pkg:all_files", "//:bazel_pins"]'
  rule //pkg:wrapped_test sh_test '["deadline:900"]' '["//pkg:wrapped_test_inner", "//pkg:all_files", "//:bazel_pins"]'
  rule //pkg:wrapped_test_inner go_test '["ci-inner", "manual"]' '["//pkg:all_files", "//:bazel_pins"]'
} > "$temp/graph.jsonl"
export STUB_GRAPH=$temp/graph.jsonl
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "lists the go_test and the wrapper, never the harness or the inner" \
  "$(is "$(cat "$temp/leg/go-tests")" "//pkg:plain_test
//pkg:wrapped_test")"

new_case "prepare downloads the workspace's Go modules in tools for a part with a label under //tools"
select_leg test-arm64 1 '["//:pass_test", "//tools/moves/registry:registry_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "runs go mod download once, in tools" "$(is "$go_calls" "tools mod download")"
select_leg test-arm64 1 '["//tools:bazelci_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
rm -f "$temp/go.log"
leg prepare test-arm64 1
check "a label of the tools package itself counts" "$(is "$go_calls" "tools mod download")"
select_leg test-arm64 1 '["//toolsx:x_test", "//packages/tools:y_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
rm -f "$temp/go.log"
leg prepare test-arm64 1
check "a package whose name only starts with tools, or holds tools deeper, does not" "$(is "$go_calls" "")"

new_case "prepare starts the second Postgres where a test of the part inherits DISPATCH_PG_STAT_DATABASE_URL, and the service step identifies it"
select_leg test-arm64 1 "[\"//:pass_test\", \"$pg_stat_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all CI_LEG_SERVICES_JSON='{"postgres":{"id":"c0ffee"}}'
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "says which test it starts it for" "$(has "$out" "  $pg_stat_test")"
check "starts it as the envoy-go job did, waits for it, and reads back its two settings" \
  "$(is "$docker_calls" "run -d --name pg-stat-statements -e POSTGRES_PASSWORD=ci -p 5433:5432 ghcr.io/cybermonklabs/legion/ci@sha256:769c2693efe456e6c27ad4f1a587a09b0bb921263051fbab0bfacced217425e7 -c shared_preload_libraries=pg_stat_statements,pg_textsearch -c pg_textsearch.compress_segments=off -c max_connections=200
exec pg-stat-statements pg_isready -q -U postgres -h 127.0.0.1
exec pg-stat-statements psql -U postgres -h 127.0.0.1 -Atc show shared_preload_libraries
exec pg-stat-statements psql -U postgres -h 127.0.0.1 -Atc show pg_textsearch.compress_segments")"
check "records the tests it started it for" "$(is "$(cat "$temp/leg/pg-stat-statements")" "$pg_stat_test")"
leg service test-arm64 1
check "the service step exits 0" "$(is "$status" 0)"
check "the service step adds the container to the job's services" \
  "$(contains "$calls" "services --services-json {\"postgres\":{\"id\":\"c0ffee\"},\"pg-stat-statements\":{\"id\":\"pg-stat-statements\"}} --images-json")"

new_case "prepare fails the leg when the second Postgres does not hold a setting asked for"
select_leg test-arm64 1 "[\"$pg_stat_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_PRELOAD=pg_stat_statements
leg prepare test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the setting" "$(contains "$err" "the Postgres on port 5433 preloads \"pg_stat_statements\", not pg_stat_statements,pg_textsearch")"
check "records no second Postgres" "$(is "$(test -e "$temp/leg/pg-stat-statements" && echo yes || echo no)" no)"

# The image cases run in a test-arm64 leg: prepare decides from the part alone, whatever the job,
# and a test-x86_64 leg's prepare also runs dispatch-e2e-prepare.sh, which this harness has not.
new_case "prepare builds the listener image where a test of the part inherits ENVOY_SMOKE_IMAGE, and the ordinary run passes it"
select_leg test-arm64 1 "[\"//:pass_test\", \"$smoke_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "says which test it builds it for" "$(has "$out" "  $smoke_test")"
check "builds it by the envoy-smoke job's command, and no held-port image" \
  "$(is "$(grep '^test ' <<<"$calls")" "test --config=ci --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE //packages/envoy:smoke_image")"
check "the build's environment holds the tag" "$(has "$calls" "images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=unset")"
check "runs no Docker command itself" "$(is "$docker_calls" "")"
check "records the variable, its tag and the test" "$(is "$(cat "$temp/leg/images")" "ENVOY_SMOKE_IMAGE=$smoke_tag $smoke_test")"
leg service test-arm64 1
rm -f "$temp/bazel.log"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "the ordinary run exits 0" "$(is "$status" 0)"
check "the ordinary run's environment holds the tag" \
  "$(is "$(grep '^images ' <<<"$calls")" "images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=unset")"
check "and no stack directory, since no test of the part inherits LEGION_ENVOY_STACK_BIN" \
  "$(is "$(grep '^stack ' <<<"$calls")" "stack LEGION_ENVOY_STACK_BIN=unset")"

new_case "prepare builds the held-port image on the listener image where a test inherits ENVOY_SMOKE_HELD_PORT_IMAGE"
select_leg test-arm64 1 "[\"$held_port_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "builds the listener image, then the held-port image, each by the envoy-smoke job's command" \
  "$(is "$(grep '^test ' <<<"$calls")" "test --config=ci --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE //packages/envoy:smoke_image
test --config=ci --test_timeout=900 --test_env=ENVOY_SMOKE_IMAGE --test_env=ENVOY_SMOKE_HELD_PORT_IMAGE //packages/envoy/infra/host/heldportwrapper:heldport_image")"
check "the held-port build's environment holds both tags" \
  "$(is "$(grep '^images ' <<<"$calls")" "images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=unset
images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=$held_port_tag")"
check "records both, each for the test that reads the held-port image" "$(is "$(cat "$temp/leg/images")" "ENVOY_SMOKE_IMAGE=$smoke_tag $held_port_test
ENVOY_SMOKE_HELD_PORT_IMAGE=$held_port_tag $held_port_test")"
leg service test-arm64 1
rm -f "$temp/bazel.log"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "the ordinary run's environment holds both tags" \
  "$(is "$(grep '^images ' <<<"$calls")" "images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=$held_port_tag")"

new_case "a failed image build fails the leg by name"
select_leg test-arm64 1 "[\"$held_port_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_FAILING_BUILD=//packages/envoy:smoke_image
leg prepare test-arm64 1
check "a failed listener image exits 1" "$(is "$status" 1)"
check "names the image, its target and the test that reads it" \
  "$(contains "$err" "building the image ENVOY_SMOKE_IMAGE=$smoke_tag (//packages/envoy:smoke_image) failed, so the tests that read it cannot run: $held_port_test")"
check "builds no held-port image on it" "$(is "$(count "$calls" "heldport_image")" 0)"
check "records no image" "$(is "$(test -e "$temp/leg/images" && echo yes || echo no)" no)"
rm -f "$temp/bazel.log"
export STUB_FAILING_BUILD=//packages/envoy/infra/host/heldportwrapper:heldport_image
leg prepare test-arm64 1
check "a failed held-port image exits 1" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "building the image ENVOY_SMOKE_HELD_PORT_IMAGE=$held_port_tag (//packages/envoy/infra/host/heldportwrapper:heldport_image) failed")"
check "records only the listener image" "$(is "$(cat "$temp/leg/images")" "ENVOY_SMOKE_IMAGE=$smoke_tag $held_port_test")"

new_case "prepare builds natsd and the listener once where tests of the part inherit LEGION_ENVOY_STACK_BIN, and the ordinary run's environment holds the directory"
select_leg test-arm64 1 "[\"//:pass_test\", \"$smoke_role_test\", \"$nats_stall_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "says which tests it builds them for" \
  "$(is "$(has "$out" "  $smoke_role_test") $(has "$out" "  $nats_stall_test")" "true true")"
check "builds both once, in packages/envoy, by the command envoy-stack.ts names, into the leg's stack directory" \
  "$(is "$go_calls" "envoy build -o $temp/$stack_bin/ ./internal/testnats/cmd/natsd ./cmd/listener")"
check "makes the directory" "$(is "$(test -d "$temp/$stack_bin" && echo yes || echo no)" yes)"
check "runs no Bazel test for it" "$(is "$(grep -c '^test ' <<<"$calls" || true)" 0)"
check "records the variable, its directory and the tests it built them for" \
  "$(is "$(cat "$temp/leg/envoy-stack")" "LEGION_ENVOY_STACK_BIN=$temp/$stack_bin $smoke_role_test $nats_stall_test")"
check "writes no runtime.bazelrc line for it" \
  "$(is "$(test -e "$temp/runtime.bazelrc.d/envoy-stack.bazelrc" && echo yes || echo no)" no)"
leg service test-arm64 1
check "the service step exits 0" "$(is "$status" 0)"
check "the frozen runtime.bazelrc does not hold the variable" \
  "$(is "$(grep -c -F LEGION_ENVOY_STACK_BIN "$temp/runtime.bazelrc" || true)" 0)"
rm -f "$temp/bazel.log"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "the ordinary run exits 0" "$(is "$status" 0)"
check "the ordinary run's environment holds the directory, for the tests that inherit it" \
  "$(is "$(grep '^stack ' <<<"$calls")" "stack LEGION_ENVOY_STACK_BIN=$temp/$stack_bin")"
check "the leg built the stack once in all, in prepare" "$(is "$(count "$go_calls" " build ")" 1)"

new_case "a failed build of natsd and the listener fails prepare by name"
select_leg test-arm64 1 "[\"$smoke_role_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_GO_BUILD_EXIT=1
leg prepare test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the build and the test that starts the stack" \
  "$(contains "$err" "building natsd and the listener (go build -o $temp/$stack_bin/ ./internal/testnats/cmd/natsd ./cmd/listener in packages/envoy) failed, so the tests that start them cannot run: $smoke_role_test")"
check "records no stack directory" "$(is "$(test -e "$temp/leg/envoy-stack" && echo yes || echo no)" no)"

new_case "prepare stamps the leg's runs where a target of the part links the contract order, leaving origin/main alone"
select_leg test-arm64 1 "[\"//:pass_test\", \"$merge_order_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "says which target it stamps for: the wrapper's inner" "$(has "$out" "  ${merge_order_test}_inner")"
check "fetches HEAD's whole history without its files, and moves no ref" \
  "$(is "$git_calls" "rev-parse --is-shallow-repository
fetch --no-tags --filter=blob:none --unshallow origin $head_sha")"
check "writes daemon-go's merge-order options for the service step" \
  "$(is "$(cat "$temp/runtime.bazelrc.d/stamp.bazelrc")" "test:ci --stamp=true
test:ci --workspace_status_command=bazel/go/contract-order-status.sh")"
check "records the target" "$(is "$(cat "$temp/leg/stamp")" "${merge_order_test}_inner")"
leg service test-arm64 1
check "the service step exits 0" "$(is "$status" 0)"
check "the frozen runtime.bazelrc holds both options" \
  "$(is "$(grep -c -x -e 'test:ci --stamp=true' -e 'test:ci --workspace_status_command=bazel/go/contract-order-status.sh' "$temp/runtime.bazelrc")" 2)"
rm -f "$temp/bazel.log"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "the ordinary run reads that file" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc test --config=ci --build_event_json_file=$temp/leg/ordinary/bep.json --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --target_pattern_file=$temp/ci-targets/parts/test-arm64-1.txt")"

new_case "a failed fetch of HEAD's history fails the leg by name"
select_leg test-arm64 1 "[\"$merge_order_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_GIT_FETCH_EXIT=128
leg prepare test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the fetch and the target" \
  "$(contains "$err" "fetching the history of $head_sha failed, so scripts/daemon-contract-order.sh cannot read the contract order for ${merge_order_test}_inner")"
check "writes no stamp option" "$(is "$(test -e "$temp/runtime.bazelrc.d/stamp.bazelrc" && echo yes || echo no)" no)"

new_case "prepare fetches HEAD's history once, before any test, where the part holds the worker image's target"
select_leg test-arm64 1 '["//:pass_test", "//packages/daemon:worker_image"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "says which target it fetches for" "$(has "$out" "  //packages/daemon:worker_image")"
check "fetches HEAD's whole history without its files, and moves no ref" \
  "$(is "$git_calls" "rev-parse --is-shallow-repository
fetch --no-tags --filter=blob:none --unshallow origin $head_sha")"
check "runs no test in prepare" "$(is "$(grep -c '^test ' <<<"$calls" || true)" 0)"
check "writes no stamp option or record, since the target links no contract order" \
  "$(is "$(test -e "$temp/runtime.bazelrc.d/stamp.bazelrc" && echo option) $(test -e "$temp/leg/stamp" && echo record)" " ")"
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "the ordinary run exits 0" "$(is "$status" 0)"
check "the leg fetched once in all, in prepare, before its test run" \
  "$(is "$(count "$git_calls" "fetch ")" 1)"

new_case "a part that holds the worker image's target and a target that links the contract order fetches once"
select_leg test-arm64 1 "[\"//packages/daemon:worker_image\", \"$merge_order_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "fetches once" "$(is "$git_calls" "rev-parse --is-shallow-repository
fetch --no-tags --filter=blob:none --unshallow origin $head_sha")"
check "names both targets it fetches for" \
  "$(is "$(has "$out" "  ${merge_order_test}_inner") $(has "$out" "  //packages/daemon:worker_image")" "true true")"
check "stamps for the target that links the order alone" "$(is "$(cat "$temp/leg/stamp")" "${merge_order_test}_inner")"

new_case "a failed fetch for the worker image's target fails the leg by name"
select_leg test-arm64 1 '["//packages/daemon:worker_image"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_GIT_FETCH_EXIT=128
leg prepare test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the fetch and the target" \
  "$(contains "$err" "fetching the history of $head_sha failed, so scripts/daemon-contract-order.sh cannot read the contract order for //packages/daemon:worker_image")"

new_case "prepare installs the PostgreSQL 18 client where the part holds api_group2_test"
select_leg test-arm64 1 "[\"//:pass_test\", \"$group2_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "runs install-postgresql-client.sh once, and no Runner.Worker case" "$(is "$script_calls" "install-postgresql-client.sh")"
check "says why" "$(contains "$out" "the part holds $group2_test, so it installs the PostgreSQL 18 client")"
rm -f "$temp/scripts.log"
export STUB_FAILING_SCRIPT=install-postgresql-client.sh
leg prepare test-arm64 1
check "a failed install exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "installing the PostgreSQL 18 client failed, so api_group2_test's restore test cannot dump the service")"

new_case "prepare runs gh_read_test's real Runner.Worker case first where the part holds that target"
select_leg test-arm64 1 '["//.github/scripts:gh_read_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "runs gh-read.test.sh --runner-worker once, and no client install" "$(is "$script_calls" "gh-read.test.sh --runner-worker")"
rm -f "$temp/scripts.log" "$temp/bazel.log"
export STUB_FAILING_SCRIPT=gh-read.test.sh
leg prepare test-arm64 1
check "a failed case exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "gh-read.test.sh --runner-worker failed: gh-read.sh did not read this job's start off its Runner.Worker")"
check "runs no Bazel command after it, as it runs first" "$(is "$calls" "")"

new_case "a job, leg or argument count it does not know is a usage error"
select_leg test-arm64 1 '[]'
leg verdict test-gpu 1
check "an unknown job exits 2" "$(is "$status" 2)"
leg verdict test-arm64 0
check "leg 0 exits 2" "$(is "$status" 2)"
leg evidence test-arm64 1
check "evidence without its run exits 2" "$(is "$status" 2)"
leg sweep test-arm64 1
check "an unknown subcommand exits 2" "$(is "$status" 2)"
check "names the usage" "$(contains "$err" "usage: ci-leg.sh validate|prepare|service|ordinary|daily|verdict <job> <leg>")"

new_case "a closed identity gate runs no Bazel command"
for use in '' false; do
  leg runner-inputs "$use"
  check "closed gate succeeds without a manifest" "$(is "$status" 0)"
  check "closed gate builds no identity helper" "$(is "$calls" '')"
done
leg runner-inputs unknown
check "an unresolved cache output is refused" "$(is "$status" 2)"
leg runner-inputs true
check "an authenticated cache exports the actual runner identities" \
  "$(is "$(cat "$temp/github-env")" "LEGION_RUNNER_TOOLS=fixture-runner
LEGION_SERVICE_IMAGES=fixture-images
LEGION_SERVICE_SETTINGS=fixture-settings")"
check "the identity build and query use pure Go" \
  "$(is "$(count "$calls" --@rules_go//go/config:pure)" 2)"
rm "$temp/github-env"
export STUB_RUNTIME_BUILD_EXIT=9
leg runner-inputs true
check "a failed identity build fails setup and exports nothing" "$(is "$status" 9)" \
  "$(is "$(test -e "$temp/github-env" && echo yes || echo no)" no)"

new_case "local selection uses its own run and head without a GitHub event"
select_leg test-arm64 1 '["//:pass_test"]' '[]' \
  ".context = \"local\" | .route = \"local\" | .run_id = \"local-4711\" | .run_attempt = \"1\" | .base_sha = \"$base_sha\""
local_leg() {
  status=0
  out=$(env -u GITHUB_EVENT_NAME -u GITHUB_SHA -u GITHUB_RUN_ID -u GITHUB_RUN_ATTEMPT \
    GITHUB_ACTIONS="${local_actions:-false}" \
    RUNNER_TEMP="$temp" CI_LEG_CONTEXT=local CI_LOCAL_RUN_ID=local-4711 CI_LOCAL_HEAD_SHA="$head_sha" \
    CI_LOCAL_OUTPUT_BASE="$temp/output-base" PATH="$work/bin:$PATH" \
    STUB_HEAD="$head_sha" STUB_GIT_LOG="$temp/git.log" STUB_LOG="$temp/bazel.log" \
    STUB_GO_LOG="$temp/go.log" STUB_DOCKER_LOG="$temp/docker.log" \
    bash "$root/.github/scripts/ci-leg.sh" "$@" 2> "$work/err") || status=$?
  err=$(< "$work/err")
  calls=$(cat "$temp/bazel.log" 2> /dev/null || true)
  go_calls=$(cat "$temp/go.log" 2> /dev/null || true)
  docker_calls=$(cat "$temp/docker.log" 2> /dev/null || true)
}
local_leg validate test-arm64 1
check "local validation accepts its own context" "$(is "$status" 0)"
printf '%s\n' CI_COMPARISON_KIND=none > "$temp/ci-targets/base.txt"
jq '.base_sha = ""' "$temp/ci-targets/selection.json" > "$temp/selection.tmp"
mv "$temp/selection.tmp" "$temp/ci-targets/selection.json"
local_leg validate test-arm64 1
check "local validation takes the shared no-base carrier without an event" "$(is "$status" 0)"
local_actions=true local_leg validate test-arm64 1
check "local context does not admit the no-base carrier inside Actions" "$(is "$status" 3)"
printf '%s\n' "$base_sha" > "$temp/ci-targets/base.txt"
jq --arg base "$base_sha" '.base_sha = $base' "$temp/ci-targets/selection.json" > "$temp/selection.tmp"
mv "$temp/selection.tmp" "$temp/ci-targets/selection.json"
printf '//:other_test\n' > "$temp/ci-targets/parts/test-arm64-1.txt"
local_leg ordinary test-arm64 1
check "a changed part is incomplete before native execution" "$(is "$status" 3)" \
  "$(contains "$err" "differs from its part file")"

select_local_docker_part() {
  select_leg test-arm64 1 "$1" '[]' \
    ".context = \"local\" | .route = \"local\" | .run_id = \"local-4711\" | .run_attempt = \"1\" |
     .base_sha = \"$base_sha\" |
     .legs[\"test-arm64\"][\"1\"].unavailable = [{label: \"//:docker_test\", reason: \"needs Docker\"}] |
     ${2:-.}"
}

new_case "local prepare continues for runnable checks sharing a part with unavailable Docker"
select_local_docker_part '["//:pass_test"]' '.legs["test-arm64"]["1"].bun_checkout = true'
local_leg validate test-arm64 1
check "validates the runnable part" "$(is "$status" 0)"
check "validation preserves the runnable label" "$(has "$out" "  //:pass_test")"
local_leg prepare test-arm64 1
check "preparation continues despite unavailable Docker" "$(is "$status" 0)"
check "preparation records this manifest" "$(is "$(cat "$temp/leg/prepared")" "$(manifest_sha)")"
check "preparation records the runnable Go environment" \
  "$(is "$(cat "$temp/leg/go-env")" "GOCACHE=$temp/go-cache
GOMODCACHE=$temp/go-mod-cache
GOROOT=$temp/go-root")"
check "the part still holds only the runnable check" \
  "$(is "$(cat "$temp/ci-targets/parts/test-arm64-1.txt")" "//:pass_test")"
check "the Docker selection remains available to the consumer" \
  "$(is "$(jq -c '.legs["test-arm64"]["1"].unavailable' "$temp/ci-targets/selection.json")" \
    '[{"label":"//:docker_test","reason":"needs Docker"}]')"
check "preparation runs no Docker" "$(is "$docker_calls" "")"
check "preparation runs no test" "$(is "$(count "$calls" 'test --config=ci')" 0)"
local_leg service test-arm64 1
check "the runnable part reaches service setup" "$(is "$status" 0)"
check "service freezes the local runtime file" "$(is "$(stat -c %a "$temp/leg/runtime.bazelrc")" 444)"
sum=$(sha256sum < "$temp/leg/runtime.bazelrc")
check "service records the runtime file's digest" \
  "$(is "$(cat "$temp/leg/runtime.bazelrc.sha256")" "${sum%% *}")"

new_case "a local unavailable-only part retains Docker metadata and runs no setup or tests"
select_local_docker_part '[]'
local_leg validate test-arm64 1
check "validates the empty runnable projection" "$(is "$status" 0)"
check "records this manifest's empty runnable part" \
  "$(is "$(cat "$temp/leg/empty-part")" "$(manifest_sha)")"
for step in prepare service ordinary daily; do
  local_leg "$step" test-arm64 1
  check "$step runs nothing for the empty runnable projection" "$(is "$status" 0)"
done
check "no Bazel command ran" "$(is "$calls" "")"
check "no host Go setup ran" "$(is "$go_calls" "")"
check "no Docker command ran" "$(is "$docker_calls" "")"
check "no prepared marker was written" "$(is "$(test -e "$temp/leg/prepared" && echo yes || echo no)" no)"
check "no runtime file was written" "$(is "$(test -e "$temp/leg/runtime.bazelrc" && echo yes || echo no)" no)"
check "the unavailable-only selection remains available to the consumer" \
  "$(is "$(jq -c '.legs["test-arm64"]["1"].unavailable' "$temp/ci-targets/selection.json")" \
    '[{"label":"//:docker_test","reason":"needs Docker"}]')"

new_case "local mixed parts still refuse user-namespace and Playwright setup"
for setting in machine_watch playwright; do
  select_local_docker_part '["//:pass_test"]' ".legs[\"test-arm64\"][\"1\"].$setting = true"
  local_leg prepare test-arm64 1
  check "$setting setup remains incomplete" "$(is "$status" 3)"
  check "$setting setup records no preparation" \
    "$(is "$(test -e "$temp/leg/prepared" && echo yes || echo no)" no)"
done
check "setup refusals run no Bazel" "$(is "$calls" "")"
check "setup refusals run no host Go" "$(is "$go_calls" "")"

new_case "local mixed parts still refuse failed Bun publication"
select_local_docker_part '["//:pass_test"]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_BUN_CHECKOUT_EXIT=9
local_leg prepare test-arm64 1
check "a failed runnable Bun setup remains incomplete" "$(is "$status" 3)"
check "names the failed Bun publication" "$(contains "$err" "publishing the declared Bun checkout failed")"
check "records no preparation after failed Bun publication" \
  "$(is "$(test -e "$temp/leg/prepared" && echo yes || echo no)" no)"
check "a failed Bun publication runs no host Go setup" "$(is "$go_calls" "")"

new_case "local mixed parts still refuse unavailable host Go"
select_local_docker_part '["//:pass_test"]'
export STUB_GO_ENV_EXIT=9
local_leg prepare test-arm64 1
check "an unavailable host Go remains incomplete" "$(is "$status" 3)"
check "names the unavailable host Go setup" "$(contains "$err" "the selected checks' Go setup is unavailable")"
check "records no preparation after unavailable host Go" \
  "$(is "$(test -e "$temp/leg/prepared" && echo yes || echo no)" no)"

new_case "the runtime writer supplies PR policy and preserves explicit step values"
select_leg test-arm64 1 '["//:pass_test","//:reports_test"]'
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "unset PR values receive the shared defaults" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=2000 LEGION_KEPT_PROPERTY_RUNS=8 LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=unset")"
export LEGION_RUN_FUZZ_ITERS=17 LEGION_KEPT_PROPERTY_RUNS=''
leg ordinary test-arm64 1
check "an explicit value and explicit empty value both win" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=17 LEGION_KEPT_PROPERTY_RUNS= LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=unset")"

summary "ci-leg.sh validates the selection, freezes runtime.bazelrc, runs the leg and reads its verdict"
