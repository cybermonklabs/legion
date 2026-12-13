#!/usr/bin/env bash
# ci-leg.sh <subcommand> <job> <leg>: the steps of one leg of a test job of ci.yaml (test-arm64,
# test-x86_64 or test-browser), from the part the targets job chose for it to the leg's verdict.
#
# What it reads: the targets job's artifact ci-targets, which the leg downloads to
# $RUNNER_TEMP/ci-targets before its first call:
#   selection.json         the run's manifest, which targets writes after every check and the
#                          partition: run_id, run_attempt, head_sha, route, complete: true, and
#                          legs.<job>.<leg> for every leg of every test job, each {labels: [...],
#                          bun_checkout, playwright, machine_watch, daily: [...]}; daily is the
#                          leg's labels tagged daily-compare, attr(tags, '\bdaily-compare\b', part);
#   parts/<job>-<leg>.txt  the leg's labels, one a line, in the manifest's order; empty for a leg
#                          that takes none;
#   base.txt               the change base targets computed, one commit id, which the script
#                          exports as LEGION_BASE_SHA to every Bazel command, so the tests that
#                          read history take it through env_inherit; or, from a run outside
#                          GitHub Actions, edited-migrations-base.sh's no-base fact
#                          CI_COMPARISON_KIND=none, which it exports in place of LEGION_BASE_SHA.
#                          With a base it exports no CI_COMPARISON_KIND, and in Actions it refuses
#                          the fact, since a run of ci.yaml always has its base. GITHUB_EVENT_NAME,
#                          which the runner sets in every step, reaches the tests the same way.
# What it writes: everything under $RUNNER_TEMP/leg/, which the job uploads whole, with hidden
# files, as the artifact bazel-bep-<job>-<leg>, in place of the one an earlier attempt of the run
# uploaded for the leg where a re-run runs the leg again; $RUNNER_TEMP/runtime.bazelrc, whose
# SHA-256 it keeps in leg/runtime.bazelrc.sha256; and, where prepare builds them, natsd and the
# listener in $RUNNER_TEMP/envoy-stack-bin. It runs from the checkout's root, whatever directory it
# is called from.
#
# The job's steps call the subcommands in this order (no step condition reads the manifest or the
# part: the script decides, so every condition of ci.yaml reads only the event):
#
#   validate  Reads selection.json, the part file and base.txt and fails, naming the reason, on: no
#             manifest; a manifest that is not one JSON object; complete other than true; a manifest
#             of another run or another head (run_id and head_sha against GITHUB_RUN_ID and
#             GITHUB_SHA), or of a later attempt (run_attempt above GITHUB_RUN_ATTEMPT); no entry
#             for this job and leg, or a malformed one; no part file; an entry whose labels differ
#             from the part file's lines; a daily set holding a label the part does not, or one
#             twice; no base.txt, or one that is neither one 40-hex commit id nor, outside
#             Actions, the no-base fact; in the local context, a base.txt other than the
#             manifest's base_sha (empty for the no-base fact). A manifest of an earlier
#             attempt of this run and head is this leg's: a re-run of the run's failed jobs runs the
#             failed legs again and not targets, so they read the ci-targets that targets uploaded
#             on the attempt that ran it. Then, in every leg, it makes the checkout hold that base
#             and points origin/main at it, as the text-checks job did for the tests that read
#             history (tools/moves/registry's TestRegistryMoves reads origin/main and the merge
#             base): edited-migrations-base.sh --require-ancestor fetches the base and connects a
#             shallow HEAD to it (MIGRATION_BASE, from the step's environment, is the dispatch
#             input), the leg fails unless the commit it prints is base.txt's, and
#             refs/remotes/origin/main is set to it. An entry with no label is a validated empty
#             part: it writes leg/empty-part, the manifest's SHA-256, and the leg runs no test.
#             bazel-cache verdict refuses an empty requested set as INCOMPLETE, so the proof that an
#             empty leg is legitimate is the selection's, never that reader's.
#   prepare   Prepares the part's tests, before any test runs: first, where the part holds
#             //.github/scripts:gh_read_test, that harness's real Runner.Worker case
#             (gh-read.test.sh --runner-worker) on this step's shell, which under Bazel has no
#             Runner.Worker among its parents, failing the leg by name when it fails; the
#             user-namespace sysctl the machine watch's tests need where the entry says
#             machine_watch; in every leg that runs a test, whatever its job, the checkout's
#             node_modules (bun on PATH), which repository checks
#             and Bun tests read, published from @bun_checkout where the entry says bun_checkout
#             (`bazel run //bazel/tools:publish_bun_checkout`), since its with_tools_test refuses
#             any other install, else the plain `bun install --frozen-lockfile --ignore-scripts`;
#             where the part holds a label under //tools, `go mod download` in tools, which fills
#             the exported GOMODCACHE with every module of the workspace's graph, since
#             legion-carry_test builds with the host go and GOPROXY=off;
#             where a test of the part inherits DISPATCH_PG_STAT_DATABASE_URL (a bazel query of the
#             part's env_inherit), a second Postgres on port 5433 that preloads pg_stat_statements,
#             the container pg-stat-statements, failing the leg unless it answers and holds its two
#             settings, recorded in leg/pg-stat-statements; where a test of the part inherits
#             ENVOY_SMOKE_IMAGE or ENVOY_SMOKE_HELD_PORT_IMAGE (the same query), the image the
#             variable names, built as the envoy-smoke job built it: under its tag
#             (legion-envoy-smoke:<GITHUB_SHA>, legion-envoy-smoke-heldport:<GITHUB_SHA>), by its
#             `bazel test` of the image target (//packages/envoy:smoke_image, and
#             //packages/envoy/infra/host/heldportwrapper:heldport_image, which builds on the
#             listener image, so a test that reads the held-port image has both built), failing
#             the leg by name when a build fails, and recorded with the tests it is built for in
#             leg/images, one `<variable>=<tag> <label>...` line each; every later subcommand
#             exports each variable leg/images records, so the ordinary and daily runs pass it to
#             the tests that inherit it; where a test of the part inherits LEGION_ENVOY_STACK_BIN
#             (the same query), natsd and the listener the Envoy stacks start, built once into
#             $RUNNER_TEMP/envoy-stack-bin, before any test runs, with the command
#             packages/envoy-client/test/envoy-stack.ts names (`go build -o <dir>/
#             ./internal/testnats/cmd/natsd ./cmd/listener` in packages/envoy), so no stack builds
#             them beside rows that read real clocks; failing the leg by name when the build fails,
#             and recorded with those tests in leg/envoy-stack, one
#             `LEGION_ENVOY_STACK_BIN=<dir> <label>...` line, which every later subcommand exports
#             as it exports leg/images, so the ordinary and daily runs pass the directory to the
#             tests that inherit it and to no other; where the part holds
#             //packages/envoy/internal/dispatch/api:api_group2_test, whose restore test dumps the
#             PostgreSQL 18 service, the PostgreSQL 18 client (install-postgresql-client.sh),
#             failing the leg by name when the install fails; where a target of the part, or the
#             inner test of a wrapper it holds, links the daemon API's contract order (x_defs
#             naming STABLE_DAEMON_CONTRACT_ORDER, a bazel query), or the part holds
#             //packages/daemon:worker_image, whose wrapper sets the build's
#             LEGION_CONTRACT_ORDER, the whole history of HEAD without its files, fetched once and
#             failing the leg by name when the fetch fails, which scripts/daemon-contract-order.sh
#             reads (origin/main stays the change base);
#             and, for the targets that link the order, the stamp daemon-go's merge-order unit gave
#             its run: runtime.bazelrc.d/stamp.bazelrc, two lines, `test:ci --stamp=true` and
#             `test:ci --workspace_status_command=bazel/go/contract-order-status.sh`, which the
#             service step adds to runtime.bazelrc, recorded with those targets in leg/stamp;
#             leg/go-tests, the part's Go tests, one label a line (go_tests: each go_test, and
#             each wrapper whose data holds a ci-inner go_test), whose executed results the
#             evidence step converts to test2json events; and, in a test-x86_64 or test-browser
#             leg, dispatch-e2e-prepare.sh over the part, which prepares only what the part's
#             Playwright tests read and uses the node_modules already there.
#   service   Writes $RUNNER_TEMP/runtime.bazelrc once, after the leg's services started, as
#             `test:ci --test_env=NAME=value` lines (test:ci, since --config=ci expands .bazelrc's
#             test:ci --test_env=NAME after every plain test line): LEGION_SERVICE_IMAGES and
#             LEGION_SERVICE_SETTINGS from `runtime-inputs services` over CI_LEG_SERVICES_JSON
#             (toJSON(job.services)), with prepare's pg-stat-statements container added where it
#             started one, and the optional CI_LEG_SERVICE_IMAGES_JSON and
#             CI_LEG_SERVICE_SETTINGS_JSON (services the job starts itself); in a test-arm64 leg,
#             GOCACHE at the one fixed path the go-daemon restore fills; then every
#             line of $RUNNER_TEMP/runtime.bazelrc.d/*.bazelrc, which a step before this one may
#             write. Each further line must be a `test:ci --<option>=<value>` line; none may name
#             LEGION_RUN_FUZZ_ITERS or LEGION_KEPT_PROPERTY_RUNS, which reach their targets from the
#             test steps' environment alone, and no --test_env name may be set twice. Then it makes
#             the file read-only and records its SHA-256 in leg/runtime.bazelrc.sha256.
#   ordinary  The ordinary run: `bazel --bazelrc=$RUNNER_TEMP/runtime.bazelrc test --config=ci` over
#             the part, its BEP in leg/ordinary/bep.json, with file:// paths for leg-evidence.sh and
#             unzipped test outputs, and --nocache_test_results where CI_LEG_FRESH is true (a fresh
#             named-job dispatch). It records Bazel's exit status in leg/ordinary/status and itself
#             succeeds: the verdict judges the run.
#   evidence  ci-leg.sh evidence <job> <leg> <ordinary|fresh>: leg-evidence.sh beside this file,
#             which keeps the run's results, testlogs and its Go tests' test2json events.
#   daily     The scheduled main run's pair, after the ordinary evidence. It refuses to start when
#             runtime.bazelrc's SHA-256 is not the one the service step recorded. With an empty daily
#             set it writes leg/daily/empty, naming the leg and its part, and runs nothing (the
#             comparator refuses an empty --target list). Else it writes the set to
#             leg/daily/set.txt, runs the fresh run over it (--nocache_test_results
#             --noremote_accept_cached --noremote_upload_local_results; BEP in leg/fresh/bep.json,
#             status in leg/fresh/status), keeps its evidence (leg-evidence.sh fresh), and calls the
#             comparator once, `bazel-cache daily` with a --target for each label of the set and
#             --artifacts leg/daily, its status in leg/daily/status and its output in
#             leg/daily/comparison.txt. It runs after a failed ordinary run too, so the pair is kept.
#   verdict   The leg's verdict. A validated empty part passes when leg/empty-part holds this
#             manifest's SHA-256. Otherwise it runs `bazel-cache verdict --command test --requested
#             <part>` over leg/ordinary/bep.json and reads its JSON, never its exit status alone
#             (it exits 0 for PASS, FAIL and INCOMPLETE): the leg passes only on outcome PASS with
#             complete true overall and for every label of the part, so a FLAKY summary or any
#             failed attempt fails it. A non-empty part whose ordinary run left no BEP fails by name.
#             Where a daily pair is owed (leg/daily exists, or this is a scheduled run of main), it
#             passes leg/daily/empty, or else judges leg/fresh/bep.json the same way over the set
#             and requires the comparator's status 0, so two equal FLAKY or FAILED results, which
#             the comparator may call equal, never pass. Each judgment is kept as
#             leg/<run>/verdict.json.
#
# Every subcommand but evidence validates the manifest first, so each acts on the same validated
# entry, and none acts on a manifest validate refused; on a validated empty part, prepare,
# service, ordinary and daily do nothing. Then each exports the variables leg/images and
# leg/envoy-stack record (export_prepared), which a subcommand before prepare finds none of. Bazel
# records its client's environment in its build events, so the script unsets the token-request
# variables before any Bazel command.
#
# Exit codes: 0 done, 1 a failure (each reason a GitHub error annotation on stderr), 2 a usage
# error.
#
# CI_LEG_CONTEXT=local uses CI_LOCAL_RUN_ID and CI_LOCAL_HEAD_SHA, not an Actions event.
# CI_LOCAL_OUTPUT_BASE is the locked consumer-owned base; CI_LOCAL_LEG_DIR keeps this part's
# evidence outside it, and CI_LOCAL_VERDICT_READER names the staged native reader. Local ordinary
# returns 0/1/3 for PASS/confirmed FAIL/INCOMPLETE; CI keeps its status-file/verdict-step contract.
# runner-inputs <cache-use-output> gates the runner identity on the cache that actually started.
# go-env <export-go-env> <environment-file> shares setup's checked host-Go exports with local setup.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
write_go_env() {
  local destination=$1 name value
  for name in GOCACHE GOMODCACHE GOROOT; do
    value=$(go env "$name") && [ -n "$value" ] || {
      echo "ci-leg: no host go answers $name for the selected checks" >&2
      return 1
    }
    printf '%s=%s\n' "$name" "$value" >> "$destination" || return 1
  done
}
if [ "${1:-}" = go-env ]; then
  [ "$#" -eq 3 ] || exit 2
  case "$2" in
    true) write_go_env "$3" ;;
    '' | false) ;;
    *) exit 2 ;;
  esac
  exit $?
fi
if [ "${1:-}" = runner-inputs ]; then
  [ "$#" -eq 2 ] || exit 2
  case "$2" in
    '' | false) exit 0 ;;
    true) ;;
    *) echo 'ci-leg: runner-inputs needs the actual cache use output (true, false or empty)' >&2; exit 2 ;;
  esac
  unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
  cd "$script_dir/../.."
  bazel build --config=ci --@rules_go//go/config:pure //tools/bazelci/cmd/runtime-inputs
  binary=$(bazel cquery --config=ci --@rules_go//go/config:pure --output=files //tools/bazelci/cmd/runtime-inputs)
  execution_root=$(bazel info --config=ci execution_root)
  mkdir -p "$RUNNER_TEMP/legion-runtime-inputs"
  cp "$execution_root/$binary" "$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs"
  "$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs" runner >> "$GITHUB_ENV"
  exit 0
fi
context=${CI_LEG_CONTEXT:-ci}
case "$context" in
  ci | local) ;;
  *) echo "ci-leg: unknown execution context $context" >&2; exit 2 ;;
esac
usage='usage: ci-leg.sh validate|prepare|service|ordinary|daily|verdict <job> <leg>, or ci-leg.sh evidence <job> <leg> <ordinary|fresh>'
command=${1:-}
case "$command:$#" in
  validate:3 | prepare:3 | service:3 | ordinary:3 | daily:3 | verdict:3 | evidence:4) ;;
  *)
    echo "::error::$usage" >&2
    exit 2
    ;;
esac
job=$2 leg=$3
case "$job" in
  test-arm64 | test-x86_64 | test-browser) ;;
  *)
    echo "::error::ci-leg: no test job $job: want test-arm64, test-x86_64 or test-browser; $usage" >&2
    exit 2
    ;;
esac
if ! [[ $leg =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::ci-leg: leg $leg is not a leg number from 1; $usage" >&2
  exit 2
fi
if [ "$command" = evidence ]; then
  exec bash "$script_dir/leg-evidence.sh" "$job" "$leg" "$4"
fi

: "${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
cd "$script_dir/../.."
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL

manifest=$RUNNER_TEMP/ci-targets/selection.json
part=$RUNNER_TEMP/ci-targets/parts/$job-$leg.txt
base_file=$RUNNER_TEMP/ci-targets/base.txt
legdir=$RUNNER_TEMP/leg
rc=$RUNNER_TEMP/runtime.bazelrc
rc_lines=$RUNNER_TEMP/runtime.bazelrc.d
rc_record=$legdir/runtime.bazelrc.sha256
in_actions=${GITHUB_ACTIONS:-}
if [ "$context" = local ]; then
  : "${CI_LOCAL_OUTPUT_BASE:?CI_LOCAL_OUTPUT_BASE must name the owned output base}"
  legdir=${CI_LOCAL_LEG_DIR:-$legdir}
  rc=$legdir/runtime.bazelrc
  rc_lines=$legdir/runtime.bazelrc.d
  rc_record=$legdir/runtime.bazelrc.sha256
  unset GITHUB_EVENT_NAME GITHUB_RUN_ID GITHUB_RUN_ATTEMPT GITHUB_SHA GITHUB_REF GITHUB_ACTIONS CI
  unset LEGION_RUNNER_TOOLS LEGION_SERVICE_IMAGES LEGION_SERVICE_SETTINGS
fi
if [ "$context" = local ]; then
  set -E
  trap 'exit 3' ERR
fi

fail() {
  echo "::error::ci-leg: $job leg $leg: $*" >&2
  if [ "$context" = local ]; then exit 3; fi
  exit 1
}

# field <name>: the manifest's field as text: a string or a number as itself, any other value as
# its type in parentheses, so a missing field reads (null).
field() {
  jq -r --arg field "$1" '.[$field] | if type == "string" or type == "number" then tostring else "(\(type))" end' "$manifest"
}

# same_run <field> <this run's value> <what a manifest whose field differs is of>: fails unless the
# manifest's field holds the value.
same_run() {
  local value
  value=$(field "$1")
  [ "$value" = "$2" ] || fail "selection manifest of $3: its $1 is $value, and this leg's is $2"
}

# no_later_attempt: fails unless the manifest's run_attempt is this leg's attempt or an earlier
# one. GitHub's "re-run failed jobs" runs the failed legs and the jobs that need them again, never
# a targets job that succeeded, so those legs download the ci-targets that targets uploaded on an
# earlier attempt of this run; same_run holds that manifest to this run and this head, which a
# re-run keeps. No attempt after this leg's has run when this leg runs, so a manifest that names
# one is no selection of this run's. An attempt number is at most nine digits here, so bash's
# arithmetic compares the two whole.
no_later_attempt() {
  local value this=${GITHUB_RUN_ATTEMPT:?GITHUB_RUN_ATTEMPT must name this attempt}
  [[ $this =~ ^[1-9][0-9]{0,8}$ ]] || fail "GITHUB_RUN_ATTEMPT is \"$this\", not an attempt number"
  value=$(field run_attempt)
  [[ $value =~ ^[1-9][0-9]{0,8}$ ]] ||
    fail "malformed selection manifest: $manifest has run_attempt $value, not an attempt number"
  ((value <= this)) || fail "selection manifest of a later attempt: its run_attempt is $value, and this leg's is $this"
}

# validate_selection: checks the manifest, the part and the base (the header's validate), sets
# labels, daily, bun_checkout, machine_watch and manifest_sha from them, and exports LEGION_BASE_SHA.
validate_selection() {
  [ -f "$manifest" ] || fail "no selection manifest: $manifest is missing (the targets job's artifact ci-targets)"
  local shape
  shape=$(jq -s -r 'if length == 1 and (.[0] | type) == "object" then "object" else "\(length) JSON value(s), the first \(.[0] | type)" end' "$manifest" 2>&1) ||
    fail "malformed selection manifest: $manifest is not JSON: $shape"
  [ "$shape" = object ] || fail "malformed selection manifest: $manifest holds $shape, not one JSON object"
  local complete
  complete=$(jq -c '.complete' "$manifest")
  [ "$complete" = true ] || fail "incomplete selection manifest: $manifest has complete $complete, not true"
  if [ "$context" = local ]; then
    same_run context local "another context"
    same_run route local "another route"
    same_run run_id "${CI_LOCAL_RUN_ID:?CI_LOCAL_RUN_ID must identify this local run}" "another run"
    same_run head_sha "${CI_LOCAL_HEAD_SHA:?CI_LOCAL_HEAD_SHA must name H}" "another head"
    same_run run_attempt 1 "another attempt"
    local actual
    actual=$(git rev-parse HEAD) || fail "the private checkout's head is unavailable"
    same_run head_sha "$actual" "another checkout"
  else
    same_run run_id "${GITHUB_RUN_ID:?GITHUB_RUN_ID must name this run}" "another run"
    no_later_attempt
    same_run head_sha "${GITHUB_SHA:?GITHUB_SHA must name the tested commit}" "another head"
    local route
    route=$(field route)
    case "${GITHUB_EVENT_NAME:-}:$route" in
      pull_request:pull_request | merge_group:group | schedule:full | workflow_dispatch:full | workflow_dispatch:group | workflow_dispatch:named | workflow_dispatch:release) ;;
      *) fail "the selection route $route does not match event ${GITHUB_EVENT_NAME:-unset}" ;;
    esac
    [ "$(field context)" != local ] || fail "a local selection cannot run in CI"
  fi
  local entry
  entry=$(jq -c --arg job "$job" --arg leg "$leg" '.legs | if type == "object" then .[$job] else null end | if type == "object" then .[$leg] else null end' "$manifest")
  [ "$entry" != null ] || fail "no entry for $job leg $leg in the selection manifest $manifest"
  jq -e '(.labels | type == "array" and all(.[]; type == "string"))
    and (.daily | type == "array" and all(.[]; type == "string"))
    and ([.bun_checkout, .machine_watch] | all(type == "boolean"))' <<<"$entry" > /dev/null 2>&1 ||
    fail "malformed entry for $job leg $leg in the selection manifest: want the label lists labels and daily and the booleans bun_checkout and machine_watch, got $entry"
  jq -e '(.labels | length) == (.labels | unique | length)
    and all(.labels[]; test("^//[^[:space:]]*:[^[:space:]]+$"))' <<<"$entry" > /dev/null ||
    fail "the selected part holds duplicate or malformed labels"
  [ -f "$part" ] || fail "no part file: $part is missing (the targets job's artifact ci-targets)"
  local listed parted
  listed=$(jq -r '.labels[]' <<<"$entry")
  parted=$(< "$part")
  if [ "$listed" != "$parted" ]; then
    diff <(printf '%s\n' "$listed") <(printf '%s\n' "$parted") >&2 || true
    fail "the selection manifest's entry for $job leg $leg differs from its part file $part (above: < the manifest, > the part)"
  fi
  local strays
  strays=$(jq -r '(.daily - .labels) | join(" ")' <<<"$entry")
  [ -z "$strays" ] || fail "the daily set of $job leg $leg names labels its part does not hold: $strays"
  jq -e '(.daily | length) == (.daily | unique | length)' <<<"$entry" > /dev/null ||
    fail "the daily set of $job leg $leg names a label twice"
  mapfile -t labels < <(jq -r '.labels[]' <<<"$entry")
  mapfile -t daily < <(jq -r '.daily[]' <<<"$entry")
  bun_checkout=$(jq -r '.bun_checkout' <<<"$entry")
  machine_watch=$(jq -r '.machine_watch' <<<"$entry")
  manifest_sha=$(sha256sum < "$manifest")
  manifest_sha=${manifest_sha%% *}
  [ -f "$base_file" ] || fail "no change base: $base_file is missing (the targets job's artifact ci-targets)"
  local base
  base=$(< "$base_file")
  if [ "$base" = CI_COMPARISON_KIND=none ]; then
    [ "$in_actions" != true ] ||
      fail "$base_file holds the no-base fact CI_COMPARISON_KIND=none, and a run of ci.yaml always has its base: edited-migrations-base.sh writes the fact outside Actions alone"
    if [ "$context" = local ]; then
      same_run base_sha "" "another base"
    fi
    unset LEGION_BASE_SHA
    export CI_COMPARISON_KIND=none
  else
    [[ $base =~ ^[0-9a-f]{40}$ ]] || fail "malformed change base: $base_file holds \"$base\", not one 40-hex commit id"
    if [ "$context" = local ]; then
      same_run base_sha "$base" "another base"
    fi
    unset CI_COMPARISON_KIND
    export LEGION_BASE_SHA=$base
  fi
  if [ "$context" = ci ]; then
    [ -n "${GITHUB_EVENT_NAME:-}" ] || fail "GITHUB_EVENT_NAME is unset or empty; the tests read it through env_inherit"
  fi
}

# frozen_rc: fails unless runtime.bazelrc is the file the service step froze.
frozen_rc() {
  [ -f "$rc_record" ] || fail "no frozen runtime.bazelrc: the service step left no $rc_record"
  [ -f "$rc" ] || fail "no $rc, which the service step froze (its SHA-256 is in $rc_record)"
  local recorded actual
  recorded=$(< "$rc_record")
  actual=$(sha256sum < "$rc")
  actual=${actual%% *}
  [ "$actual" = "$recorded" ] || fail "$rc changed since the service step froze it: its SHA-256 was $recorded and is $actual"
}

# point_origin_main: the checkout holds the change base, and origin/main names it. A run with no
# base leaves origin/main as it is.
point_origin_main() {
  if [ -z "${LEGION_BASE_SHA:-}" ]; then
    echo "ci-leg: $job leg $leg: no change base (CI_COMPARISON_KIND=none), so origin/main stays as it is"
    return 0
  fi
  local fetched
  fetched=$("$script_dir/edited-migrations-base.sh" --require-ancestor) ||
    fail "edited-migrations-base.sh --require-ancestor failed, so the checkout does not hold the change base $LEGION_BASE_SHA"
  [ "$fetched" = "$LEGION_BASE_SHA" ] ||
    fail "the checkout's change base is $fetched, and the targets job's base.txt names $LEGION_BASE_SHA"
  git update-ref refs/remotes/origin/main "$LEGION_BASE_SHA"
  echo "ci-leg: $job leg $leg: origin/main is the change base $LEGION_BASE_SHA"
}

cmd_validate() {
  if [ "$context" = ci ]; then point_origin_main; fi
  mkdir -p "$legdir"
  if [ "${#labels[@]}" -eq 0 ]; then
    printf '%s\n' "$manifest_sha" > "$legdir/empty-part"
    echo "ci-leg: $job leg $leg: a validated empty part (selection.json $manifest_sha); the leg runs no test and passes"
  else
    echo "ci-leg: $job leg $leg runs ${#labels[@]} target(s):"
    printf '  %s\n' "${labels[@]}"
  fi
}

cmd_prepare() {
  if [ "$context" = local ]; then
    local unavailable
    unavailable=$(jq -r --arg job "$job" --arg leg "$leg" '.legs[$job][$leg].unavailable[]? | "\(.label): \(.reason)"' "$manifest")
    [ -z "$unavailable" ] || fail "selected checks not run: $unavailable"
    [ "$machine_watch" = false ] || fail "selected checks need CI's user-namespace setup"
    [ "$(jq -r --arg job "$job" --arg leg "$leg" '.legs[$job][$leg].playwright' "$manifest")" = false ] ||
      fail "selected checks need CI's Playwright setup"
    if [ "$bun_checkout" = true ]; then
      bazel run --config=ci //bazel/tools:publish_bun_checkout || fail "publishing the declared Bun checkout failed"
    elif [ -f package.json ]; then
      bun install --frozen-lockfile --ignore-scripts || fail "the selected checks' Bun setup is unavailable"
    fi
    mkdir -p "$legdir"
    : > "$legdir/go-env"
    write_go_env "$legdir/go-env" || fail "the selected checks' Go setup is unavailable"
    printf '%s\n' "$manifest_sha" > "$legdir/prepared"
    return
  fi
  # gh-read.sh reads the job's start off the Runner.Worker process among its parents. A test under
  # Bazel has none (the Bazel server is no child of this step), so gh_read_test skips that case;
  # this step's shell is a child of the Runner.Worker, so the case runs here, first, early in the
  # job, where its check that the job started less than 30 minutes ago holds.
  if holds //.github/scripts:gh_read_test; then
    echo "ci-leg: $job leg $leg: the part holds //.github/scripts:gh_read_test, so its real Runner.Worker case runs on this step's shell"
    bash "$script_dir/gh-read.test.sh" --runner-worker ||
      fail "gh-read.test.sh --runner-worker failed: gh-read.sh did not read this job's start off its Runner.Worker (its output above)"
  fi
  if [ "$machine_watch" = true ]; then
    # The machine watch's tests start user namespaces, which the runner's AppArmor refuses an
    # unprivileged process by default.
    sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true
  fi
  if [ "$bun_checkout" = true ]; then
    bazel run --config=ci //bazel/tools:publish_bun_checkout
  else
    bun install --frozen-lockfile --ignore-scripts
  fi
  local tools=false label
  for label in "${labels[@]}"; do
    case "$label" in
      //tools:* | //tools/*) tools=true ;;
    esac
  done
  if [ "$tools" = true ]; then
    (cd tools && go mod download) || fail "go mod download in tools failed, so legion-carry_test's offline build would miss modules"
  fi
  # The tests that inherit DISPATCH_PG_STAT_DATABASE_URL read a second Postgres that preloads
  # pg_stat_statements, which the job's service, held to postgres-service-settings.sh --command,
  # does not. The workflow sets the variable to this container's port, 5433.
  local pg_stat
  pg_stat=$(inheritors DISPATCH_PG_STAT_DATABASE_URL)
  if [ -n "$pg_stat" ]; then
    echo "ci-leg: $job leg $leg: starting the Postgres that preloads pg_stat_statements, for:"
    sed 's/^/  /' <<<"$pg_stat"
    start_pg_stat
    # The service step adds the container to the services whose identities it writes.
    mkdir -p "$legdir"
    printf '%s\n' "$pg_stat" > "$legdir/pg-stat-statements"
  fi
  # The images the part's tests run, each named by a variable they inherit. The held-port image's
  # build reads the listener image (its BASE), so a test that reads only the held-port image has
  # both built.
  local smoke held_port
  smoke=$(inheritors ENVOY_SMOKE_IMAGE)
  held_port=$(inheritors ENVOY_SMOKE_HELD_PORT_IMAGE)
  if [ -n "$smoke$held_port" ]; then
    build_image ENVOY_SMOKE_IMAGE "legion-envoy-smoke:$GITHUB_SHA" "$(printf '%s\n' "$smoke" "$held_port" | sed '/^$/d' | sort -u)" \
      --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE //packages/envoy:smoke_image
  fi
  if [ -n "$held_port" ]; then
    build_image ENVOY_SMOKE_HELD_PORT_IMAGE "legion-envoy-smoke-heldport:$GITHUB_SHA" "$held_port" \
      --test_timeout=900 --test_env=ENVOY_SMOKE_IMAGE --test_env=ENVOY_SMOKE_HELD_PORT_IMAGE \
      //packages/envoy/infra/host/heldportwrapper:heldport_image
  fi
  # The tests that start an Envoy stack (packages/envoy-client/test/envoy-stack.ts) and the role
  # takeover smoke start natsd and the listener from the directory LEGION_ENVOY_STACK_BIN names and
  # build neither, so no build runs beside their rows that read real clocks.
  local stack
  stack=$(inheritors LEGION_ENVOY_STACK_BIN)
  if [ -n "$stack" ]; then
    build_envoy_stack "$stack"
  fi
  # The API's restore test (TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce, which
  # api_group2_test's group of packages/envoy/internal/dispatch/api/test_groups.bzl holds) dumps the
  # PostgreSQL 18 service, which takes the PostgreSQL 18 client the runner image lacks.
  if holds //packages/envoy/internal/dispatch/api:api_group2_test; then
    echo "ci-leg: $job leg $leg: the part holds //packages/envoy/internal/dispatch/api:api_group2_test, so it installs the PostgreSQL 18 client"
    timeout -k 5 300 bash "$script_dir/install-postgresql-client.sh" ||
      fail "installing the PostgreSQL 18 client failed, so api_group2_test's restore test cannot dump the service (its output above)"
  fi
  # The targets that read HEAD's whole history through scripts/daemon-contract-order.sh: those
  # that link the daemon API's contract order (x_defs naming STABLE_DAEMON_CONTRACT_ORDER), a test
  # of the part or the inner test a wrapper holds in its data, whose stamp's status command runs
  # it; and the worker image's target, whose wrapper runs it for the build's LEGION_CONTRACT_ORDER
  # (packages/daemon/worker-image.sh). One fetch serves them all, before any test runs.
  local stamped readers
  stamped=$(query_part "the part's targets that link the contract order" \
    "attr(x_defs, \"\\bSTABLE_DAEMON_CONTRACT_ORDER\\b\", deps($(part_set), 1))")
  readers=$stamped
  if holds //packages/daemon:worker_image; then
    readers=$(printf '%s\n' "$stamped" //packages/daemon:worker_image | sed '/^$/d')
  fi
  if [ -n "$readers" ]; then
    fetch_history "$readers"
  fi
  if [ -n "$stamped" ]; then
    stamp_leg "$stamped"
  fi
  # The part's Go tests, whose executed results the evidence step converts to test2json events.
  mkdir -p "$legdir"
  go_tests > "$legdir/go-tests"
  case "$job" in
    test-x86_64 | test-browser) bash "$script_dir/dispatch-e2e-prepare.sh" "$part" ;;
  esac
}

# holds <label>: true when the part holds the label.
holds() {
  local label
  for label in "${labels[@]}"; do
    [ "$label" != "$1" ] || return 0
  done
  return 1
}

# part_set: the part as a query's set, set("<label>" ...).
part_set() {
  local quoted=() label
  for label in "${labels[@]}"; do
    quoted+=("\"$label\"")
  done
  printf 'set(%s)' "${quoted[*]}"
}

# query_part <what> <query>: the labels the bazel query prints, one a line. The query goes through
# a file, since a part's set can outgrow a command line, and a failed query fails the leg, naming
# what it asked for.
query_part() {
  local file="$RUNNER_TEMP/ci-leg-part.query"
  printf '%s\n' "$2" > "$file"
  bazel query --query_file="$file" --output=label || fail "the query of $1 failed"
}

# inheritors <variable>: the labels of the part whose env_inherit names the variable, one a line.
# The query reads each test's env_inherit, so a test that declares the variable later needs no
# edit here.
inheritors() {
  query_part "the part's tests that inherit $1" "attr(env_inherit, \"\\b$1\\b\", $(part_set))"
}

# go_tests: the part's Go tests, one label a line: each go_test of the part, and each test whose
# data holds a ci-inner go_test, a wrapper whose test.log is that inner's output (bazel/go/defs.bzl;
# .github/scripts/go_name_lists.py's rule, which the targets job holds every wrapper to, its args
# naming that inner). One query reads the part's tests and the ci-inner go_tests in their data, a
# level deep, so it loads no more of the graph than their packages; a failed query fails the leg.
go_tests() {
  local file="$RUNNER_TEMP/ci-leg-part.query" rules
  printf '%s\n' "let p = $(part_set) in kind(\"(go|sh)_test rule\", \$p) + attr(tags, \"\\bci-inner\\b\", kind(\"^go_test rule\$\", labels(data, \$p)))" > "$file"
  rules=$(bazel query --query_file="$file" --output=streamed_jsonproto --noproto:rule_inputs_and_outputs \
    --noproto:locations --proto:output_rule_attrs=data,tags) || fail "the query of the part's Go tests failed"
  jq -rn '
    def listed($name): [.attribute[]? | select(.name == $name) | .stringListValue[]?];
    def inner: listed("tags") | any(.[]; . == "ci-inner");
    [inputs | select(.type == "RULE") | .rule] as $rules
    | [$rules[] | select(.ruleClass == "go_test" and inner) | .name] as $inners
    | $rules[] | select(inner | not)
    | select(.ruleClass == "go_test" or any(listed("data")[]; . as $item | any($inners[]; . == $item)))
    | .name' <<<"$rules"
}

# fetch_history <targets, one a line>: the whole history of HEAD, without its files, for the
# targets that read it through scripts/daemon-contract-order.sh, which refuses a shallow clone and
# reads main's first-parent line from origin/main. The fetch is the one daemon-go's merge-order unit
# and the worker image's build job ran; HEAD's history holds the change base, and origin/main stays
# the base validate pointed it at. A checkout that is not shallow fetches nothing.
fetch_history() {
  local readers=$1
  echo "ci-leg: $job leg $leg: the checkout holds HEAD's whole history for scripts/daemon-contract-order.sh, for:"
  sed 's/^/  /' <<<"$readers"
  if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
    timeout -k 5 180 git fetch --no-tags --filter=blob:none --unshallow origin "$GITHUB_SHA" ||
      fail "fetching the history of $GITHUB_SHA failed, so scripts/daemon-contract-order.sh cannot read the contract order for $(paste -sd ' ' - <<<"$readers")"
  fi
}

# stamp_leg <targets, one a line>: stamps the leg's test runs with the daemon API's contract order,
# as daemon-go's merge-order unit stamped its run (--stamp
# --workspace_status_command=bazel/go/contract-order-status.sh), and records the targets in
# leg/stamp. The two options go in runtime.bazelrc.d/stamp.bazelrc, which the service step adds to
# the frozen runtime.bazelrc, so the ordinary and the daily runs take them and no other leg does.
# The status command runs scripts/daemon-contract-order.sh over the history fetch_history fetched.
stamp_leg() {
  local stamped=$1
  echo "ci-leg: $job leg $leg: stamping the leg's test runs with the contract order, for:"
  sed 's/^/  /' <<<"$stamped"
  mkdir -p "$rc_lines" "$legdir"
  printf '%s\n' "test:ci --stamp=true" "test:ci --workspace_status_command=bazel/go/contract-order-status.sh" > "$rc_lines/stamp.bazelrc"
  printf '%s\n' "$stamped" > "$legdir/stamp"
}

# build_image <variable> <tag> <labels, one a line> <bazel test argument>...: builds the image the
# labels read through the variable, by a run of its image target (the last argument), and fails
# the leg by name when the build fails. It exports the variable to the builds after it, and records
# it with the labels in leg/images, from which each later subcommand exports it (export_prepared).
build_image() {
  local variable=$1 tag=$2 readers=$3
  shift 3
  local target=${!#} named
  named=$(paste -sd ' ' - <<<"$readers")
  echo "ci-leg: $job leg $leg: building the image $variable=$tag ($target), for:"
  sed 's/^/  /' <<<"$readers"
  export "$variable=$tag"
  bazel test --config=ci "$@" ||
    fail "building the image $variable=$tag ($target) failed, so the tests that read it cannot run: $named"
  mkdir -p "$legdir"
  printf '%s=%s %s\n' "$variable" "$tag" "$named" >> "$legdir/images"
}

# build_envoy_stack <tests, one a line>: builds natsd and the listener once into
# $RUNNER_TEMP/envoy-stack-bin, by the command packages/envoy-client/test/envoy-stack.ts names, in
# packages/envoy, and fails the leg by name when the build fails. It exports LEGION_ENVOY_STACK_BIN
# to the builds after it, and records it with the tests in leg/envoy-stack, from which each later
# subcommand exports it (export_prepared), so only the tests that inherit it see it.
build_envoy_stack() {
  local readers=$1 dir=$RUNNER_TEMP/envoy-stack-bin named
  named=$(paste -sd ' ' - <<<"$readers")
  echo "ci-leg: $job leg $leg: building natsd and the listener once into $dir (LEGION_ENVOY_STACK_BIN), for:"
  sed 's/^/  /' <<<"$readers"
  mkdir -p "$dir"
  (cd packages/envoy && go build -o "$dir/" ./internal/testnats/cmd/natsd ./cmd/listener) ||
    fail "building natsd and the listener (go build -o $dir/ ./internal/testnats/cmd/natsd ./cmd/listener in packages/envoy) failed, so the tests that start them cannot run: $named"
  export "LEGION_ENVOY_STACK_BIN=$dir"
  mkdir -p "$legdir"
  printf 'LEGION_ENVOY_STACK_BIN=%s %s\n' "$dir" "$named" > "$legdir/envoy-stack"
}

# export_prepared: exports each variable leg/images and leg/envoy-stack record, so this
# subcommand's Bazel commands pass what prepare readied, an image's tag or the Envoy stack's
# directory, to the tests that inherit its variable.
export_prepared() {
  local record assignment
  for record in "$legdir/images" "$legdir/envoy-stack"; do
    [ -f "$record" ] || continue
    while read -r assignment _; do
      export "${assignment?}"
    done < "$record"
  done
  if [ "$context" = local ] && [ -f "$legdir/go-env" ]; then
    while IFS= read -r assignment; do
      case "$assignment" in
        GOCACHE=* | GOMODCACHE=* | GOROOT=*) export "$assignment" ;;
        *) fail "malformed setup export in $legdir/go-env" ;;
      esac
    done < "$legdir/go-env"
  fi
}

# start_pg_stat: the second Postgres on port 5433, from the pgvector-textsearch row of
# .github/ci-images.yaml with pg_stat_statements preloaded, as the envoy-go job started it; fails
# unless it answers and holds the two settings asked for.
start_pg_stat() {
  docker run -d --name pg-stat-statements -e POSTGRES_PASSWORD=ci -p 5433:5432 ghcr.io/cybermonklabs/legion/ci@sha256:769c2693efe456e6c27ad4f1a587a09b0bb921263051fbab0bfacced217425e7 -c shared_preload_libraries=pg_stat_statements,pg_textsearch -c pg_textsearch.compress_segments=off -c max_connections=200
  local ready=false value
  for _ in $(seq 1 60); do
    if docker exec pg-stat-statements pg_isready -q -U postgres -h 127.0.0.1; then
      ready=true
      break
    fi
    sleep 2
  done
  if [ "$ready" != true ]; then
    docker logs pg-stat-statements >&2 || true
    fail "the Postgres that preloads pg_stat_statements did not answer pg_isready within 120 s (its log above)"
  fi
  value=$(docker exec pg-stat-statements psql -U postgres -h 127.0.0.1 -Atc 'show shared_preload_libraries')
  [ "$value" = pg_stat_statements,pg_textsearch ] ||
    fail "the Postgres on port 5433 preloads \"$value\", not pg_stat_statements,pg_textsearch"
  value=$(docker exec pg-stat-statements psql -U postgres -h 127.0.0.1 -Atc 'show pg_textsearch.compress_segments')
  [ "$value" = off ] || fail "the Postgres on port 5433 has pg_textsearch.compress_segments \"$value\", not off"
}

cmd_service() {
  [ ! -e "$rc" ] || fail "$rc exists already; the service step writes it once"
  local services=${CI_LEG_SERVICES_JSON:-}
  if [ -f "$legdir/pg-stat-statements" ]; then
    services=$(jq -c '(if . == null then {} else . end) + {"pg-stat-statements": {id: "pg-stat-statements"}}' <<<"${services:-null}")
  fi
  if [ "$context" = local ]; then
    mkdir -p "$legdir"
    [ -f "$legdir/prepared" ] && [ "$(< "$legdir/prepared")" = "$manifest_sha" ] ||
      fail "the selected checks' preparation did not complete"
    : > "$rc"
  else
    bazel run --config=ci //tools/bazelci/cmd/runtime-inputs -- services \
      --services-json "$services" \
      --images-json "${CI_LEG_SERVICE_IMAGES_JSON:-}" \
      --settings-json "${CI_LEG_SERVICE_SETTINGS_JSON:-}" \
      --bazelrc "$rc"
    [ -s "$rc" ] || fail "runtime-inputs services wrote no $rc"
  fi
  # Runner bytes are keyed by runtime-inputs runner, service bytes/settings by the command above,
  # and target data, tools, arguments and execution configuration by Bazel itself. Do not hash
  # the caller: an unrelated workflow comment is not a runtime dependency. Uncovered host,
  # browser-payload, Docker/kernel and test-owned service inputs keep their targets external.
  local lines=()
  if [ "$context" = ci ] && [ "$job" = test-arm64 ]; then
    lines+=("test:ci --test_env=GOCACHE=/home/runner/.cache/go-build")
  fi
  local file line
  for file in "$rc_lines"/*.bazelrc; do
    [ -f "$file" ] || continue
    while IFS= read -r line || [ -n "$line" ]; do
      [ -n "$line" ] || continue
      [[ $line =~ ^test:ci\ --[a-z_]+=[^[:space:]] ]] ||
        fail "$file: \"$line\" is no test:ci --<option>=<value> line"
      case "$line" in
        *LEGION_RUN_FUZZ_ITERS* | *LEGION_KEPT_PROPERTY_RUNS*)
          fail "$file: \"$line\" names a variable that reaches its targets from the test step's environment alone"
          ;;
      esac
      lines+=("$line")
    done < "$file"
  done
  local twice
  twice=$({ cat "$rc"; printf '%s\n' "${lines[@]}"; } | sed -n 's/^test:ci --test_env=\([^=]*\)=.*/\1/p' | sort | uniq -d | paste -sd ' ' -)
  [ -z "$twice" ] || fail "runtime.bazelrc would set $twice more than once"
  if [ "${#lines[@]}" -gt 0 ]; then
    printf '%s\n' "${lines[@]}" >> "$rc"
  fi
  chmod a-w "$rc"
  mkdir -p "$legdir"
  local sum
  sum=$(sha256sum < "$rc")
  printf '%s\n' "${sum%% *}" > "$rc_record"
  echo "ci-leg: $job leg $leg: froze $rc, SHA-256 ${sum%% *}:"
  cat "$rc"
}

cmd_ordinary() {
  frozen_rc
  local fresh=()
  case "${CI_LEG_FRESH:-}" in
    true) fresh=(--nocache_test_results) ;;
    '' | false) ;;
    *) fail "CI_LEG_FRESH is $CI_LEG_FRESH; want true, false or empty" ;;
  esac
  mkdir -p "$legdir/ordinary"
  local startup=() argv
  if [ "$context" = local ]; then
    [ -f "$legdir/prepared" ] && [ "$(< "$legdir/prepared")" = "$manifest_sha" ] ||
      fail "the selected checks' preparation did not complete"
    startup=(--batch "--output_base=$CI_LOCAL_OUTPUT_BASE")
  fi
  argv=(bazel "${startup[@]}" --bazelrc="$rc" test --config=ci "${fresh[@]}"
    --build_event_json_file="$legdir/ordinary/bep.json" --nobuild_event_json_file_path_conversion
    --nozip_undeclared_test_outputs --target_pattern_file="$part")
  if [ "$context" = local ]; then
    : "${CI_LOCAL_VERDICT_READER:?CI_LOCAL_VERDICT_READER must name the staged bazel-cache}"
    exec python3 "$script_dir/ci-leg-native.py" "$CI_LOCAL_VERDICT_READER" "$part" "$legdir/ordinary" "${argv[@]}"
  fi
  : > "$legdir/ordinary/bep.json"
  local status=0
  "${argv[@]}" || status=$?
  printf '%s\n' "$status" > "$legdir/ordinary/status"
  echo "ci-leg: $job leg $leg: the ordinary run exited $status; the verdict step judges its BEP"
}

cmd_daily() {
  mkdir -p "$legdir/daily"
  frozen_rc
  if [ "${#daily[@]}" -eq 0 ]; then
    jq -n --arg leg "$job-$leg" --arg part "$part" \
      '{leg: $leg, part: $part, labels: $ARGS.positional, comparison: "none owed: the part holds no daily-compare target"}' \
      --args "${labels[@]}" > "$legdir/daily/empty"
    echo "ci-leg: $job leg $leg: the part holds no daily-compare target, so no fresh run and no comparison"
    return 0
  fi
  printf '%s\n' "${daily[@]}" > "$legdir/daily/set.txt"
  mkdir -p "$legdir/fresh"
  local status=0
  bazel --bazelrc="$rc" test --config=ci --nocache_test_results --noremote_accept_cached --noremote_upload_local_results \
    --build_event_json_file="$legdir/fresh/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs --target_pattern_file="$legdir/daily/set.txt" || status=$?
  printf '%s\n' "$status" > "$legdir/fresh/status"
  local evidence=0
  bash "$script_dir/leg-evidence.sh" "$job" "$leg" fresh || evidence=$?
  local targets=() label
  for label in "${daily[@]}"; do
    targets+=(--target "$label")
  done
  status=0
  bazel --bazelrc="$rc" run --config=ci //tools/bazelci/cmd/bazel-cache -- daily \
    --cached-bep "$legdir/ordinary/bep.json" --fresh-bep "$legdir/fresh/bep.json" \
    --suite "$job-$leg" "${targets[@]}" --artifacts "$legdir/daily" > "$legdir/daily/comparison.txt" || status=$?
  printf '%s\n' "$status" > "$legdir/daily/status"
  cat "$legdir/daily/comparison.txt"
  echo "ci-leg: $job leg $leg: the fresh run exited $(< "$legdir/fresh/status") and the comparator $status; the verdict step judges both"
  [ "$evidence" -eq 0 ] || fail "keeping the fresh run's evidence failed: leg-evidence.sh exited $evidence"
}

problems=()
problem() {
  echo "::error::ci-leg: $job leg $leg: $*" >&2
  problems+=("$*")
}

# judge <run> <requested labels file>: reads bazel-cache verdict's judgment of leg/<run>/bep.json
# over the labels, kept as leg/<run>/verdict.json, and names each reason it is not a pass.
judge() {
  local run=$1 requested=$2
  local bep=$legdir/$run/bep.json verdict=$legdir/$run/verdict.json
  if [ ! -f "$bep" ]; then
    problem "a non-empty part whose $run run left no BEP: $bep is missing"
    return 0
  fi
  local status=0
  bazel --bazelrc="$rc" run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test \
    --requested "$requested" "$bep" > "$verdict" || status=$?
  if [ "$status" -ne 0 ]; then
    problem "the verdict reader failed on the $run run's BEP: it exited $status"
    return 0
  fi
  if ! jq -e 'type == "object" and (.outcome | type) == "string" and (.targets | type) == "array"' "$verdict" > /dev/null 2>&1; then
    problem "the verdict reader printed no judgment of the $run run: $(head -c 300 "$verdict")"
    return 0
  fi
  local reasons reason
  reasons=$(jq -r --rawfile requested "$requested" --arg run "$run" '
    ($requested | split("\n") | map(select(length > 0))) as $want
    | (reduce .targets[] as $t ({}; .[$t["label"]] = $t)) as $by
    | (if .outcome == "PASS" and .complete == true then empty
       else "the \($run) run is \(.outcome), complete \(.complete)\(if (.reasons // []) == [] then "" else ": " + (.reasons | join("; ")) end)" end),
      ($want[] as $wanted | $by[$wanted] as $t
       | if $t == null then "\($wanted): no judgment in the \($run) run"
         elif $t.outcome == "PASS" and $t.complete == true then empty
         else "\($wanted): \($t.outcome), complete \($t.complete): \([$t.reasons[]?, ($t.configurations[]? | .reasons[]?)] | join("; "))" end)
  ' "$verdict")
  while IFS= read -r reason; do
    [ -z "$reason" ] || problem "$reason"
  done <<< "$reasons"
}

cmd_verdict() {
  if [ "${#labels[@]}" -eq 0 ]; then
    local recorded=
    if [ -f "$legdir/empty-part" ]; then
      recorded=$(< "$legdir/empty-part")
    fi
    [ "$recorded" = "$manifest_sha" ] ||
      fail "an empty part with no record of its validation: $legdir/empty-part holds \"$recorded\", not selection.json's SHA-256 $manifest_sha"
    echo "ci-leg: $job leg $leg: PASS, a validated empty part (selection.json $manifest_sha)"
    return 0
  fi
  judge ordinary "$part"
  if [ -d "$legdir/daily" ] || { [ "${GITHUB_EVENT_NAME:-}" = schedule ] && [ "${GITHUB_REF:-}" = refs/heads/main ]; }; then
    if [ -f "$legdir/daily/empty" ]; then
      echo "ci-leg: $job leg $leg: no daily comparison owed ($legdir/daily/empty)"
    elif [ ! -f "$legdir/daily/set.txt" ]; then
      problem "a daily pair is owed and the daily step left neither $legdir/daily/empty nor its set $legdir/daily/set.txt"
    else
      judge fresh "$legdir/daily/set.txt"
      local compared=missing
      if [ -f "$legdir/daily/status" ]; then
        compared=$(< "$legdir/daily/status")
      fi
      [ "$compared" = 0 ] || problem "the daily comparator's status is $compared, not 0 ($legdir/daily/comparison.txt)"
    fi
  fi
  if [ "${#problems[@]}" -gt 0 ]; then
    echo "ci-leg: $job leg $leg: FAIL, ${#problems[@]} reason(s) above" >&2
    exit 1
  fi
  echo "ci-leg: $job leg $leg: PASS, every label of its part PASS and complete"
}

validate_selection
export_prepared
if [ "$command" = ordinary ] || [ "$command" = daily ]; then
  case "$(field route)" in
    pull_request | local)
      export LEGION_RUN_FUZZ_ITERS=${LEGION_RUN_FUZZ_ITERS-2000}
      export LEGION_KEPT_PROPERTY_RUNS=${LEGION_KEPT_PROPERTY_RUNS-8}
      ;;
    *)
      export LEGION_RUN_FUZZ_ITERS=${LEGION_RUN_FUZZ_ITERS-}
      export LEGION_KEPT_PROPERTY_RUNS=${LEGION_KEPT_PROPERTY_RUNS-}
      ;;
  esac
fi
case "$command" in
  validate) cmd_validate ;;
  verdict) cmd_verdict ;;
  *)
    if [ "${#labels[@]}" -eq 0 ]; then
      echo "ci-leg: $job leg $leg: a validated empty part, so $command runs nothing"
      exit 0
    fi
    "cmd_$command"
    ;;
esac
