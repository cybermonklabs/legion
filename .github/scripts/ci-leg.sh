#!/usr/bin/env bash
# ci-leg.sh <subcommand> <job> <leg>: the steps of one leg of a test job of ci.yaml (test-arm64,
# test-x86_64 or test-browser), from the part the targets job chose for it to the leg's verdict.
#
# What it reads: the targets job's artifact ci-targets, which the leg downloads to
# $RUNNER_TEMP/ci-targets before its first call:
#   selection.json         the run's manifest, which targets writes after every check and the
#                          partition: run_id, run_attempt, head_sha, route, complete: true, and
#                          legs.<job>.<leg> for every leg of every test job, each {labels: [...],
#                          bun_checkout, playwright, dispatch_host, docs_chromium, machine_watch,
#                          dispatch_build_cache, docker, env_inherit: [...], daily: [...],
#                          daily_withheld: {...}, step_minutes}; env_inherit is every variable a
#                          test of the part, or a rule its data reaches, declares in its
#                          env_inherit, and step_minutes the test step's limit, which the ordinary
#                          run's deadline reads;
#   parts/<job>-<leg>.txt  the leg's labels, one a line, in the manifest's order; empty for a leg
#                          that takes none;
#   base.txt               the change base targets computed, one commit id, which the script
#                          exports as LEGION_BASE_SHA to every Bazel command, for the change_base
#                          repositories (bazel/change_base.bzl), with REGISTRY_MODE,
#                          REGISTRY_HEAD_SHA and REGISTRY_BASE_SHA for the registry check's history
#                          repository; no test inherits any of them. It writes the base and the
#                          tested commit to the change-range file $RUNNER_TEMP/change-range.env,
#                          which it names in LEGION_CHANGE_RANGE_FILE: the tests that read history
#                          inherit that path, the same in every run, and read the file when they
#                          run (bazel/sh/checkout.sh, tools/moves/registry), so neither commit
#                          enters an action key; or, from a run outside GitHub Actions,
#                          edited-migrations-base.sh's no-base fact CI_COMPARISON_KIND=none, which
#                          it exports in place of LEGION_BASE_SHA. With a base it exports no
#                          CI_COMPARISON_KIND, and in Actions it refuses the fact, since a run of
#                          ci.yaml always has its base. GITHUB_EVENT_NAME, which the runner sets in
#                          every step, reaches the tests through env_inherit.
# What it writes: everything under $RUNNER_TEMP/leg/, which the job uploads whole, with hidden
# files, as the artifact bazel-bep-<job>-<leg>, in place of the one an earlier attempt of the run
# uploaded for the leg where a re-run runs the leg again; $RUNNER_TEMP/runtime.bazelrc, whose
# SHA-256 it keeps in leg/runtime.bazelrc.sha256. It runs from the checkout's root, whatever
# directory it is called from.
#
# The job's steps call the subcommands in this order (every job condition of ci.yaml reads only
# the event; the step conditions read what restores writes, and the script decides the rest):
#
#   restores  Validates the manifest and reads the part, after its download and before any
#             restore, and appends to $GITHUB_OUTPUT: empty=true where the part holds no label, a
#             class that selected nothing (targets.py gives such a class one leg, since GitHub
#             fails a job whose matrix has no row), and its entry says no docker, else empty=false,
#             so an empty leg skips every restore, install and setup step and runs only this
#             script's steps, while an empty part whose entry says docker (targets.py gives the
#             test Docker's canary, a ci-step test in no part, to its class's one empty leg where
#             the class selects nothing else) sets up, runs the canary's step, and is then passed
#             by validate, ordinary and verdict as a validated empty part; go-envoy-infra=true
#             where it holds that entry's one host-go reader,
#             //packages/envoy/infra/host:host_pulumilive_test (a test-x86_64 test), else
#             go-envoy-infra=false, so no other leg downloads the entry (its size since the fill's
#             darwin vet left it is unmeasured; it was 1.2 GB with it);
#             go-envoy-test=true on a test-x86_64
#             leg that holds a label, whose host-go tests build the envoy module's commands, and on
#             a test-arm64 leg only where it holds
#             //packages/envoy/cmd/dispatch-readme-guard:readme_guard, that job's one test that
#             builds them (the base commit's Dispatch server, from git history), else
#             go-envoy-test=false; dispatch-build-cache, the entry's
#             fact; docker, the entry's fact that the part holds a requires-docker test or that
#             targets.py gave the leg the canary's step, so the leg starts the test Docker and runs
#             its canary first (ci.yaml); and, for each tool an install step of ci.yaml puts at a
#             path its tests read from a variable and puts on no PATH (so the platform identity,
#             LEGION_PLATFORM, is the same with it or without it), <tool>=true where the entry's
#             env_inherit (the variables the part's tests, and the rules their data reaches,
#             declare) holds that variable, else <tool>=false: uv (LEGION_TEST_UV) and
#             docker-plugin (ENVOY_INFRA_DOCKER_PLUGIN), so a leg installs only what its tests read
#             (Claude Code and Codex are declared tools of the tests that run them,
#             bazel/tools/defs.bzl, which no leg installs). A leg number the manifest does not hold
#             fails here, first, as validate says. It runs no Bazel command.
#   validate  Reads selection.json, the part file and base.txt and fails, naming the reason, on: no
#             manifest; a manifest that is not one JSON object; complete other than true; a manifest
#             of another run or another head (run_id and head_sha against GITHUB_RUN_ID and
#             GITHUB_SHA), or of a later attempt (run_attempt above GITHUB_RUN_ATTEMPT); no entry
#             for this job and leg, which refuses a leg number the manifest does not hold (targets
#             writes each job's legs 1 to the count its selection needs, and the job's matrix is
#             those numbers), or a malformed one; no part file; an entry whose labels differ
#             from the part file's lines; a daily set holding a label the part does not, or one
#             twice; no base.txt, or one that is neither one 40-hex commit id nor, outside
#             Actions, the no-base fact. A manifest of an earlier
#             attempt of this run and head is this leg's: a re-run of the run's failed jobs runs the
#             failed legs again and not targets, so they read the ci-targets that targets uploaded
#             on the attempt that ran it. Then, in every leg, it checks that the leg's own
#             checkout holds that base as an ancestor of the commit the leg tests, and points
#             origin/main at it for the tests that read history (tools/moves/registry's
#             TestRegistryMoves reads origin/main and the merge base): a shallow checkout, a base
#             the checkout does not hold and a base that is no ancestor of HEAD each fail the leg
#             by name, since the leg's step "Fetch HEAD's and main's history, without their
#             files" put that history there before any of this. An entry with no label is a
#             validated empty part: it writes leg/empty-part, the manifest's SHA-256, and the leg
#             runs no test.
#             bazel-cache verdict refuses an empty requested set as INCOMPLETE, so the proof that an
#             empty leg is legitimate is the selection's, never that reader's.
#   omp       In a test-x86_64 leg whose entry's env_inherit holds LEGION_TEST_OMP, the Oh My Pi
#             build .omp-pin names, from Bazel's declared repository of it (//bazel/tools:omp, held
#             to the worker image's ARG OMP_SHA256), which reads the archive from the repository
#             cache setup-bazel restored and downloads it only where that cache lacks it, laid out
#             at $RUNNER_TEMP/omp-<the archive's sha256>; no other leg lays it out. A failed build
#             fails the leg by name, and so does a repository whose row names no sha256. It is
#             recorded in leg/omp, one `LEGION_TEST_OMP=<binary>` line, which every later
#             subcommand exports as it exports leg/images.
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
#             where a test of the part inherits ENVOY_SMOKE_IMAGE or ENVOY_SMOKE_HELD_PORT_IMAGE (a
#             bazel query of the part's env_inherit), the listener
#             image, built in this leg by its Bazel image target //packages/envoy:smoke_image
#             (with --nocache_test_results: a cached result would load no image into this
#             runner's Docker), and the held-port image built on it by its own image target,
#             //packages/envoy/infra/host/heldportwrapper:heldport_image, where needed;
#             targets.py puts every such test in test-x86_64's image leg, so one leg of a run
#             builds them, and no other waits for it. Each image target is built here once: both
#             carry ci-shared-image, which every route leaves out of the selection, so a part that
#             holds one, whose ordinary run would build it again, fails the leg by name. Each tag
#             names the digest of its image's declared inputs (image-input-tag.sh), and the
#             held-port image's names the listener image's tag too, since it is built on that
#             image: a tag named by the commit would change on every run, and with it the action
#             key of every test that reads the image.
#             A failed build fails the leg by name, and so does a build after which Docker holds
#             no image of the tag, or one whose platform is not linux/amd64, the platform the
#             readers run (`docker image inspect`, its ID and platform). The images are recorded
#             with the tests that read them in leg/images, one `<variable>=<tag> <label>...` line
#             each; every later subcommand exports each recorded variable, so the ordinary and daily
#             runs pass it to the tests that inherit it; where a test of the part inherits
#             DISPATCH_MODULES_MODE (the same query), the boundary check's choice of check or
#             check --exact, which only the change's history decides and its sandboxed tree does
#             not hold: dispatch-modules-mode.sh's answer in this checkout, which validate made
#             hold the change base, as exact for `check --exact` and check for `check`, a failure
#             or any other answer failing the leg by name, recorded with those tests in
#             leg/dispatch-modules-mode, one `DISPATCH_MODULES_MODE=<mode> <label>...` line, which
#             every later subcommand exports as it exports leg/images, so the ordinary run passes
#             the mode to the tests that inherit it, in their keys;
#             and, where a target of the part, or the inner test of a wrapper it holds, links the
#             daemon API's contract order (x_defs naming STABLE_DAEMON_CONTRACT_ORDER, a bazel
#             query), the stamp daemon-go's merge-order unit gave
#             its run: runtime.bazelrc.d/stamp.bazelrc, two lines, `test:ci --stamp=true` and
#             `test:ci --workspace_status_command=bazel/go/contract-order-status.sh`, which the
#             service step adds to runtime.bazelrc, recorded with those targets in leg/stamp;
#             leg/go-tests, the part's Go tests, one label a line (go_tests: each go_test, and
#             each wrapper whose data holds a ci-inner go_test), whose executed results the
#             evidence step converts to test2json events; and, in a test-x86_64 or test-browser
#             leg, dispatch-e2e-prepare.sh over the leg's entry in the manifest, which makes only
#             the browser preparations its playwright, dispatch_host and docs_chromium facts name,
#             never reading a label, and uses the node_modules already there.
#   service   Writes $RUNNER_TEMP/runtime.bazelrc once, after the leg's services started, as
#             `test:ci --test_env=NAME=value` lines (test:ci, since --config=ci expands the
#             test:ci --test_env=NAME lines of bazel/rc/ci-test-env.bazelrc after every plain test
#             line): LEGION_SERVICE_IMAGES and
#             LEGION_SERVICE_SETTINGS from `runtime-inputs services` over the job's own container,
#             which every test of test-browser runs in: BROWSER_IMAGE and
#             BROWSER_CONTAINER_OPTIONS, which a test-browser leg fails by name without, while a
#             host leg's are the identities of no service. The job's services (its Postgres, its
#             NATS) are in neither: a test that reads one is external, so it
#             executes whatever its key. In a test-browser leg whose entry says playwright
#             (a Dispatch Playwright target, which starts the service "dispatch-browser" in the
#             browser container), the two identities of `runtime-inputs browser <lane>` in their
#             place instead: the bytes those targets run that no target declares (the contracts
#             bundle prepare built, the generated API types and OpenAPI document, the leg's tools,
#             the container's image and options from BROWSER_IMAGE and BROWSER_CONTAINER_OPTIONS,
#             and its PostgreSQL server), as main's dispatch-browser workflow declared them before
#             each shard, the lane pull-request on the pull_request route and full on every other,
#             built and run from the checkout's root, which it reads, so they enter the shards'
#             keys; a failed run, or an output other than the two assignments, fails the leg by
#             name. In a test-arm64 leg,
#             GOCACHE at the one fixed path the Go restores fill; then every
#             line of $RUNNER_TEMP/runtime.bazelrc.d/*.bazelrc, which a step before this one may
#             write. Each further line must be a `test:ci --<option>=<value>` line; none may name
#             LEGION_RUN_FUZZ_ITERS or LEGION_KEPT_PROPERTY_RUNS, which reach their targets from the
#             test steps' environment alone, and no --test_env name may be set twice. Then it makes
#             the file read-only and records its SHA-256 in leg/runtime.bazelrc.sha256.
#   ordinary  The ordinary run: `bazel --bazelrc=$RUNNER_TEMP/runtime.bazelrc test --config=ci` over
#             the part, its BEP in leg/ordinary/bep.json, with file:// paths for leg-evidence.sh and
#             unzipped test outputs, and --nocache_test_results where CI_LEG_FRESH is true (a fresh
#             named-job dispatch). A lost remote-cache input is recovered inside that one command
#             (bazel/rc/ci.bazelrc's build:ci --rewind_lost_inputs), and Bazel's restart of the whole command
#             after one is off (--experimental_remote_cache_eviction_retries=0), since each restart
#             truncates the BEP file and would erase a test that failed before it. It records
#             Bazel's exit status in leg/ordinary/status, and succeeds unless the run was cut: the
#             verdict judges the run. It cuts the run itself at the leg's deadline, 60 s
#             (CI_LEG_DEADLINE_MARGIN_SECONDS) before the step's limit, the entry's step_minutes,
#             counted from this shell's start: the step runs this script with `exec`, so this shell
#             is the step's. The runner's signals at the step's limit (SIGINT, then SIGTERM 7.5 s
#             later) and on the run's cancel reach this shell on a host leg, and none reaches it in
#             a job container, where they stop only the host's docker exec client. It runs Bazel in
#             the background and sends the client a SIGINT for each of the first two of those
#             events, the deadline and the signals together (each only cancels; a third makes the
#             client kill its server hard), then waits for the client to exit. A cut run writes its
#             status as `<Bazel's exit> cut: <why>, and Bazel was interrupted` and fails the step,
#             so the evidence, upload and verdict steps after it run, except on a cancelled run.
#             A run that ends with no cut and not 0 is followed by end_left_server: when the
#             server still holds a command's lock (a client that lost its server, exit 37, leaves
#             one), it ends the server that the output base the run's BEP names records, so the
#             steps after this one, which would wait for that lock with no bound, start a new one.
#             An entry with no step_minutes of at least 2 fails the step by name. Where Bazel
#             exits 33 or 37, it stops a server that still runs and keeps the server's logs and
#             the kernel's out-of-memory lines in leg/ordinary/server/ (server_failure). Beside the
#             run it keeps each test's cores and memory every 2 s in
#             leg/ordinary/proc-samples.jsonl (proc_sampler.py). Before Bazel starts,
#             `leg-evidence.sh ledger` writes the run's pre-execution Go ledger, which
#             tools/bazelci/cmd/ci-test-results reads from the run's artifact, under
#             leg/<run>/go-test-events/bazel/: invocations.jsonl, the one line {"name":
#             "<job>-<leg>"}, and in <job>-<leg>/ targets.txt, the labels the run requests, and an
#             empty executed.jsonl, so a missing or cut BEP never reads as a run with nothing in it.
#   evidence  ci-leg.sh evidence <job> <leg> <ordinary|fresh>: leg-evidence.sh beside this file,
#             which keeps the run's results, testlogs and its Go tests' test2json events (each
#             executed result's file listed in the ledger's executed.jsonl), then the rest of the
#             run's Go ledger, where the run has one: a copy of its BEP as bep.json, and
#             go-targets.txt, the labels of leg/go-tests that the BEP configured, executed or
#             reused: each go_test, and each wrapper whose data holds a ci-inner go_test, as a Go
#             service_test does, never a shell service_test. A run that started no bazel test (a
#             validated empty part) has no ledger, and gets none. It validates no manifest, and
#             exits with leg-evidence.sh's status.
#   daily     The daily pair, on a run that owes it (CI_DAILY_PAIR true): the leg's daily set again
#             from nothing, then `bazel-cache daily` over the two BEPs, with Bazel told not to wait
#             for a held lock (--noblock_for_lock), as the verdict's read is.
#             why: .github/ci-notes/ci-caches.md#the-daily-run-with-no-cache
#   verdict   The leg's verdict. A validated empty part passes when leg/empty-part holds this
#             manifest's SHA-256. Otherwise it runs `bazel-cache verdict --command test --requested
#             <part>` over leg/ordinary/bep.json and reads its JSON, never its exit status alone
#             (it exits 0 for PASS, FAIL and INCOMPLETE): the leg passes only on outcome PASS with
#             complete true overall and for every label of the part, so a FLAKY summary or any
#             failed attempt fails it. A non-empty part whose ordinary run left no BEP fails by name.
#             The read runs with --noblock_for_lock: nothing else in the step runs Bazel, so a held
#             lock is the ordinary run's command, whose server end_left_server did not end or whose
#             client outlived its step, and the read fails the leg at once by name (Bazel's exit 9)
#             where it would wait for that lock with no bound.
#             Where a daily pair is owed, it also judges the run from nothing the same way, and
#             requires leg/fresh/cache-hits.txt empty and the comparator's status 0.
#   failed-targets
#             After a failed verdict: leg-failed-targets.sh beside this file, under the frozen rc.
#
# Every subcommand but evidence validates the manifest first, so each acts on the same validated
# entry, and none acts on a manifest validate refused; on a validated empty part, prepare,
# service, ordinary and daily do nothing. Then each exports the variables leg/images, leg/omp and
# leg/dispatch-modules-mode record (export_prepared), which a subcommand before prepare finds none
# of. Bazel records its client's environment in its build events, so the script unsets the
# token-request variables before any Bazel command.
#
# Exit codes: 0 done, 1 a failure (each reason a GitHub error annotation on stderr), 2 a usage
# error.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
usage='usage: ci-leg.sh restores|validate|omp|prepare|service|ordinary|daily|verdict|failed-targets <job> <leg>, or ci-leg.sh evidence <job> <leg> <ordinary|fresh>'
command=${1:-}
case "$command:$#" in
  restores:3 | validate:3 | omp:3 | prepare:3 | service:3 | ordinary:3 | daily:3 | verdict:3 | failed-targets:3 | evidence:4) ;;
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
if [ "$command" = evidence ] && [ "$4" != ordinary ] && [ "$4" != fresh ]; then
  echo "::error::ci-leg: evidence keeps an ordinary or a fresh run, not $4; $usage" >&2
  exit 2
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
# The image targets prepare builds for the tests that read their images, each tagged
# ci-shared-image so that no route selects it and no ordinary run builds it again.
SMOKE_IMAGE_TARGET=//packages/envoy:smoke_image
HELD_PORT_IMAGE_TARGET=//packages/envoy/infra/host/heldportwrapper:heldport_image
# The run from nothing: an output base no other invocation uses, so every action of the set
# executes, and no convenience symlinks, so bazel-testlogs stays the ordinary run's.
fresh_base=$RUNNER_TEMP/bazel-from-nothing
FROM_NOTHING=(--remote_cache= --noremote_accept_cached --noremote_upload_local_results --nocache_test_results --experimental_convenience_symlinks=ignore)

fail() {
  echo "::error::ci-leg: $job leg $leg: $*" >&2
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
# labels, daily, inherited (the entry's env_inherit), bun_checkout, playwright, machine_watch and
# manifest_sha from them, and exports LEGION_BASE_SHA.
validate_selection() {
  [ -f "$manifest" ] || fail "no selection manifest: $manifest is missing (the targets job's artifact ci-targets)"
  local shape
  shape=$(jq -s -r 'if length == 1 and (.[0] | type) == "object" then "object" else "\(length) JSON value(s), the first \(.[0] | type)" end' "$manifest" 2>&1) ||
    fail "malformed selection manifest: $manifest is not JSON: $shape"
  [ "$shape" = object ] || fail "malformed selection manifest: $manifest holds $shape, not one JSON object"
  local complete
  complete=$(jq -c '.complete' "$manifest")
  [ "$complete" = true ] || fail "incomplete selection manifest: $manifest has complete $complete, not true"
  same_run run_id "${GITHUB_RUN_ID:?GITHUB_RUN_ID must name this run}" "another run"
  no_later_attempt
  same_run head_sha "${GITHUB_SHA:?GITHUB_SHA must name the tested commit}" "another head"
  local entry
  entry=$(jq -c --arg job "$job" --arg leg "$leg" '.legs | if type == "object" then .[$job] else null end | if type == "object" then .[$leg] else null end' "$manifest")
  [ "$entry" != null ] || fail "no entry for $job leg $leg in the selection manifest $manifest"
  jq -e '(.labels | type == "array" and all(.[]; type == "string"))
    and (.daily | type == "array" and all(.[]; type == "string"))
    and (.env_inherit | type == "array" and all(.[]; type == "string"))
    and ([.bun_checkout, .playwright, .machine_watch, .dispatch_build_cache, .docker] | all(type == "boolean"))' <<<"$entry" > /dev/null 2>&1 ||
    fail "malformed entry for $job leg $leg in the selection manifest: want the label lists labels and daily, the variable list env_inherit and the booleans bun_checkout, playwright, machine_watch, dispatch_build_cache and docker, got $entry"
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
  playwright=$(jq -r '.playwright' <<<"$entry")
  machine_watch=$(jq -r '.machine_watch' <<<"$entry")
  dispatch_build_cache=$(jq -r '.dispatch_build_cache' <<<"$entry")
  mapfile -t inherited < <(jq -r '.env_inherit[]' <<<"$entry")
  docker=$(jq -r '.docker' <<<"$entry")
  manifest_sha=$(sha256sum < "$manifest")
  manifest_sha=${manifest_sha%% *}
  [ -f "$base_file" ] || fail "no change base: $base_file is missing (the targets job's artifact ci-targets)"
  local base
  base=$(< "$base_file")
  if [ "$base" = CI_COMPARISON_KIND=none ]; then
    [ "${GITHUB_ACTIONS:-}" != true ] ||
      fail "$base_file holds the no-base fact CI_COMPARISON_KIND=none, and a run of ci.yaml always has its base: edited-migrations-base.sh writes the fact outside Actions alone"
  else
    [[ $base =~ ^[0-9a-f]{40}$ ]] || fail "malformed change base: $base_file holds \"$base\", not one 40-hex commit id"
  fi
  [ -n "${GITHUB_EVENT_NAME:-}" ] || fail "GITHUB_EVENT_NAME is unset or empty; the tests read it through env_inherit"
  if [ "$base" = CI_COMPARISON_KIND=none ]; then
    unset LEGION_BASE_SHA
    export CI_COMPARISON_KIND=none
  else
    unset CI_COMPARISON_KIND
    export LEGION_BASE_SHA=$base
  fi
  unset REGISTRY_BASE_SHA
  export REGISTRY_MODE=head REGISTRY_HEAD_SHA="$GITHUB_SHA"
  # A merge group checks each commit of its merged range, and so does a dispatch of main and the
  # merge bot's staging push on the group route, which merges members as a group does.
  if [ "$GITHUB_EVENT_NAME" = merge_group ] ||
     { [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ "${GITHUB_REF:-}" = refs/heads/main ]; } ||
     { [ "$GITHUB_EVENT_NAME" = push ] && [ "$(field route)" = group ] &&
       [[ ${GITHUB_REF:-} == refs/heads/automation/merge-bot/* ]]; }; then
    export REGISTRY_MODE=merged-range
  fi
  if [ -n "${LEGION_BASE_SHA:-}" ]; then
    export REGISTRY_BASE_SHA="$LEGION_BASE_SHA"
  fi
  # The change range changes on every run, so it reaches the tests as a file at a path that is the
  # same in every run, never as their environment, which is in their action keys. The variables
  # above stay in Bazel's client environment, which a repository rule reads and no test inherits.
  local range=$RUNNER_TEMP/change-range.env
  {
    printf 'REGISTRY_HEAD_SHA=%s\n' "$GITHUB_SHA"
    if [ -n "${LEGION_BASE_SHA:-}" ]; then
      printf 'LEGION_BASE_SHA=%s\nREGISTRY_BASE_SHA=%s\n' "$LEGION_BASE_SHA" "$LEGION_BASE_SHA"
    fi
  } > "$range"
  export LEGION_CHANGE_RANGE_FILE=$range
  export LEGION_BROWSER_IDENTITY_FILE="$RUNNER_TEMP/run-identity.env"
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

# point_origin_main: the checkout holds the change base base.txt names, as an ancestor of the
# commit this leg tests, and origin/main names it. The leg's step "Fetch HEAD's and main's
# history, without their files" put HEAD's whole history in the checkout, so this reads git and
# fetches nothing: a shallow checkout, a base the checkout does not hold, and a base that is no
# ancestor of HEAD each fail the leg by name rather than being fetched past, since each of them
# means this leg tests another history than the one targets measured. The reads run with
# GIT_NO_LAZY_FETCH=1: the history step makes the checkout a partial clone of origin, where git
# would otherwise fetch a commit it lacks the moment a read names it. A run with no base leaves
# origin/main as it is.
point_origin_main() {
  if [ -z "${LEGION_BASE_SHA:-}" ]; then
    echo "ci-leg: $job leg $leg: no change base (CI_COMPARISON_KIND=none), so origin/main stays as it is"
    return 0
  fi
  local shallow status
  shallow=$(git rev-parse --is-shallow-repository) ||
    fail "git could not read whether this checkout is shallow, so whether it holds the change base $LEGION_BASE_SHA is unknown"
  [ "$shallow" = false ] ||
    fail "this checkout is shallow (git rev-parse --is-shallow-repository printed \"$shallow\"), so its history ends at a cut and the change base $LEGION_BASE_SHA cannot be read in it: the leg's step \"Fetch HEAD's and main's history, without their files\" runs .github/scripts/fetch-main-history.sh before this one"
  GIT_NO_LAZY_FETCH=1 git cat-file -e "$LEGION_BASE_SHA^{commit}" 2> /dev/null ||
    fail "the checkout holds no commit $LEGION_BASE_SHA, the change base the targets job's base.txt names"
  status=0
  GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor "$LEGION_BASE_SHA" "$GITHUB_SHA" || status=$?
  case "$status" in
    0) ;;
    1) fail "the change base $LEGION_BASE_SHA, which the targets job's base.txt names, is no ancestor of $GITHUB_SHA, the commit this leg tests" ;;
    *) fail "git could not read whether the change base $LEGION_BASE_SHA is an ancestor of $GITHUB_SHA (git merge-base --is-ancestor exited $status)" ;;
  esac
  git update-ref refs/remotes/origin/main "$LEGION_BASE_SHA"
  echo "ci-leg: $job leg $leg: the checkout holds the change base $LEGION_BASE_SHA under HEAD $GITHUB_SHA, and origin/main is that base"
}

cmd_validate() {
  point_origin_main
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
  # The listener image, which is also the base of the held-port image: built here, in the one leg
  # whose part holds its readers, and only here. A cached result of its image target would load
  # no image. Both image targets carry ci-shared-image, which no route selects, so a part holding
  # one would build it twice: once here and once in the ordinary run.
  local image
  for image in "$SMOKE_IMAGE_TARGET" "$HELD_PORT_IMAGE_TARGET"; do
    ! holds "$image" ||
      fail "the part holds $image, an image target this step builds for the tests that read its image, so the ordinary run would build it again: tag it ci-shared-image, which targets.py leaves out of every selection"
  done
  local smoke held_port readers smoke_tag held_port_tag
  smoke=$(inheritors ENVOY_SMOKE_IMAGE)
  held_port=$(inheritors ENVOY_SMOKE_HELD_PORT_IMAGE)
  if [ -n "$smoke$held_port" ]; then
    readers=$(printf '%s\n' "$smoke" "$held_port" | sed '/^$/d' | sort -u)
    smoke_tag=$(image_tag legion-envoy-smoke "$SMOKE_IMAGE_TARGET")
    build_image ENVOY_SMOKE_IMAGE "$smoke_tag" "$readers" \
      --nocache_test_results --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE "$SMOKE_IMAGE_TARGET"
  fi
  if [ -n "$held_port" ]; then
    held_port_tag=$(image_tag legion-envoy-smoke-heldport "$HELD_PORT_IMAGE_TARGET" "$smoke_tag")
    build_image ENVOY_SMOKE_HELD_PORT_IMAGE "$held_port_tag" "$held_port" \
      --test_timeout=900 --test_env=ENVOY_SMOKE_IMAGE --test_env=ENVOY_SMOKE_HELD_PORT_IMAGE \
      "$HELD_PORT_IMAGE_TARGET"
  fi
  # The boundary check (//.github/scripts:dispatch_boundary) runs check or check --exact by the
  # change's history, which its sandboxed tree does not hold: dispatch-modules-mode.sh reads it
  # here, once, before any test runs, and the check takes the answer from DISPATCH_MODULES_MODE.
  local modes
  modes=$(inheritors DISPATCH_MODULES_MODE)
  if [ -n "$modes" ]; then
    dispatch_modules_mode "$modes"
  fi
  # The targets whose stamp's status command runs scripts/daemon-contract-order.sh, which refuses
  # a shallow clone and reads main's first-parent line from origin/main: those that link the
  # daemon API's contract order (x_defs naming STABLE_DAEMON_CONTRACT_ORDER), a test of the part
  # or the inner test a wrapper holds in its data. The worker image's target reads that history
  # too, for the build's LEGION_CONTRACT_ORDER (packages/daemon/worker-image.sh), and needs no
  # stamp. The leg's step "Fetch HEAD's and main's history, without their files" put the history
  # both read in the checkout before any of this, so nothing is fetched here.
  local stamped
  stamped=$(query_part "the part's targets that link the contract order" \
    "attr(x_defs, \"\\bSTABLE_DAEMON_CONTRACT_ORDER\\b\", deps($(part_set), 1))")
  if [ -n "$stamped" ]; then
    stamp_leg "$stamped"
  fi
  # The part's Go tests, whose executed results the evidence step converts to test2json events.
  mkdir -p "$legdir"
  go_tests > "$legdir/go-tests"
  case "$job" in
    test-x86_64 | test-browser) bash "$script_dir/dispatch-e2e-prepare.sh" "$manifest" "$job" "$leg" ;;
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

# go_tests lists the part's Go tests and public shell or service wrappers that directly hold a
# ci-inner Go test. Their test.log contains that inner test's output. The query loads the part's
# tests and their direct Go inputs; a failed query fails the leg.
go_tests() {
  local file="$RUNNER_TEMP/ci-leg-part.query" rules
  printf '%s\n' "let p = $(part_set) in kind(\"(go|sh|service|timed_service)_test rule\", \$p) + attr(tags, \"\\bci-inner\\b\", kind(\"^go_test rule\$\", labels(data, \$p)))" > "$file"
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

# stamp_leg <targets, one a line>: stamps the leg's test runs with the daemon API's contract order,
# as daemon-go's merge-order unit stamped its run (--stamp
# --workspace_status_command=bazel/go/contract-order-status.sh), and records the targets in
# leg/stamp. The two options go in runtime.bazelrc.d/stamp.bazelrc, which the service step adds to
# the frozen runtime.bazelrc, so the ordinary and the daily runs take them and no other leg does.
# The status command runs scripts/daemon-contract-order.sh over HEAD's history, which the leg's
# step "Fetch HEAD's and main's history, without their files" fetched.
stamp_leg() {
  local stamped=$1
  echo "ci-leg: $job leg $leg: stamping the leg's test runs with the contract order, for:"
  sed 's/^/  /' <<<"$stamped"
  mkdir -p "$rc_lines" "$legdir"
  printf '%s\n' "test:ci --stamp=true" "test:ci --workspace_status_command=bazel/go/contract-order-status.sh" > "$rc_lines/stamp.bazelrc"
  printf '%s\n' "$stamped" > "$legdir/stamp"
}

# image_tag <image name> <image target> [<base image tag>]: the tag of the image the target builds,
# <name>:<digest>, the digest that of the target's declared inputs (image-input-tag.sh), and for an
# image built on another image, the digest of that digest and the base image's tag: a tag changes
# when the image's inputs do, and only then.
image_tag() {
  local tag digest
  tag=$(bash "$script_dir/image-input-tag.sh" "$1" "$2") ||
    fail "image-input-tag.sh could not name the declared inputs of $2, so the image it builds has no tag"
  if [ "$#" -eq 3 ]; then
    digest=$(printf '%s\n%s\n' "${tag#*:}" "$3" | sha256sum)
    tag="$1:${digest%% *}"
  fi
  printf '%s\n' "$tag"
}

# build_image <variable> <tag> <labels, one a line> <bazel test argument>...: builds the image the
# labels read through the variable, by a run of its image target (the last argument), and fails
# the leg by name when the build fails, or when Docker then holds no image of the tag, or one of a
# platform other than linux/amd64, which every reader runs. It exports the variable to the builds
# after it, and records it with the labels in leg/images, from which each later subcommand exports
# it (export_prepared).
build_image() {
  local variable=$1 tag=$2 readers=$3
  shift 3
  local target=${!#} named identity
  named=$(paste -sd ' ' - <<<"$readers")
  echo "ci-leg: $job leg $leg: building the image $variable=$tag ($target), for:"
  sed 's/^/  /' <<<"$readers"
  export "$variable=$tag"
  bazel test --config=ci "$@" ||
    fail "building the image $variable=$tag ($target) failed, so the tests that read it cannot run: $named"
  identity=$(docker image inspect --format '{{.Id}} {{.Os}}/{{.Architecture}}' "$tag") ||
    fail "$target built, but Docker holds no image $tag, so the tests that read $variable cannot run: $named"
  [[ $identity =~ ^sha256:[0-9a-f]{64}\ linux/amd64$ ]] ||
    fail "the image $tag that $target built is \"$identity\", not one image ID on linux/amd64, the platform the tests that read $variable run: $named"
  echo "ci-leg: $job leg $leg: $variable=$tag is ${identity% *}, ${identity##* }"
  mkdir -p "$legdir"
  printf '%s=%s %s\n' "$variable" "$tag" "$named" >> "$legdir/images"
}

inherits() {
  local name
  for name in "${inherited[@]}"; do
    [ "$name" != "$1" ] || return 0
  done
  return 1
}

# The layout's path names the archive's sha256, so it keys each test that inherits LEGION_TEST_OMP
# by the pinned bytes, as install-omp's path did.
prepare_omp() {
  local why="the part's env_inherit holds LEGION_TEST_OMP" base files binary row digest dir
  echo "ci-leg: $job leg $leg: laying out Oh My Pi from //bazel/tools:omp, since $why"
  bazel build --config=ci //bazel/tools:omp //bazel/tools:omp_row ||
    fail "building //bazel/tools:omp failed, so the tests that run Oh My Pi cannot run ($why)"
  base=$(bazel info --config=ci output_base) || fail "reading Bazel's output base for //bazel/tools:omp failed ($why)"
  # One query expression: cquery reads its arguments as one expression, which two bare labels are not.
  files=$(bazel cquery --config=ci --output=files 'set(//bazel/tools:omp //bazel/tools:omp_row)') ||
    fail "reading the files of //bazel/tools:omp failed ($why)"
  binary=$(sed -n '/\/bin\/omp$/p' <<<"$files")
  row=$(sed -n '/\/ci_tools_row\.txt$/p' <<<"$files")
  [ -n "$binary" ] && [ -n "$row" ] && [ -f "$base/$row" ] ||
    fail "//bazel/tools:omp and //bazel/tools:omp_row name no bin/omp and ci_tools_row.txt under $base (cquery printed: $files)"
  # The row is `<pin> <version> <sha256>` (bazel/ci_tools.bzl, pinned_release_archive).
  read -r _ _ digest _ < "$base/$row" || true
  [[ $digest =~ ^[0-9a-f]{64}$ ]] ||
    fail "$row names no sha256 of the Oh My Pi archive (it reads \"$(< "$base/$row")\")"
  dir=$RUNNER_TEMP/omp-$digest
  rm -rf "$dir"
  mkdir -p "$dir"
  cp -a "$base/${binary%/bin/omp}/." "$dir/" || fail "laying out Oh My Pi at $dir failed"
  [ -x "$dir/bin/omp" ] || fail "$dir/bin/omp is no executable after the layout"
  export "LEGION_TEST_OMP=$dir/bin/omp"
  mkdir -p "$legdir"
  printf 'LEGION_TEST_OMP=%s\n' "$dir/bin/omp" > "$legdir/omp"
  echo "ci-leg: $job leg $leg: LEGION_TEST_OMP=$dir/bin/omp, the archive of sha256 $digest"
}

# dispatch_modules_mode <labels, one a line>: dispatch-modules-mode.sh's choice for the boundary
# check, in this checkout, which validate made hold the change base: DISPATCH_MODULES_MODE=exact for
# its `check --exact` and check for its `check`. It fails the leg by name when the script fails or
# answers anything else, and records the variable with the labels in leg/dispatch-modules-mode,
# from which each later subcommand exports it (export_prepared).
dispatch_modules_mode() {
  local readers=$1 named chosen mode
  named=$(paste -sd ' ' - <<<"$readers")
  chosen=$("$script_dir/dispatch-modules-mode.sh") ||
    fail "dispatch-modules-mode.sh failed, so whether $named runs check or check --exact is unknown (its reason is above)"
  case $chosen in
    check) mode=check ;;
    "check --exact") mode=exact ;;
    *) fail "dispatch-modules-mode.sh printed \"$chosen\", neither check nor check --exact, for $named" ;;
  esac
  echo "ci-leg: $job leg $leg: DISPATCH_MODULES_MODE=$mode (dispatch-modules-mode.sh chose $chosen), for:"
  sed 's/^/  /' <<<"$readers"
  export "DISPATCH_MODULES_MODE=$mode"
  mkdir -p "$legdir"
  printf 'DISPATCH_MODULES_MODE=%s %s\n' "$mode" "$named" > "$legdir/dispatch-modules-mode"
}

# export_prepared: exports each variable leg/images, leg/omp and leg/dispatch-modules-mode record,
# so this subcommand's Bazel commands pass what prepare readied, an image's tag, Oh My Pi's path or
# the boundary check's mode, to the tests that inherit its variable.
export_prepared() {
  local record assignment
  for record in "$legdir/images" "$legdir/omp" "$legdir/dispatch-modules-mode"; do
    [ -f "$record" ] || continue
    while read -r assignment _; do
      export "${assignment?}"
    done < "$record"
  done
}

# browser_identities: writes runtime.bazelrc's two service identities from `runtime-inputs browser
# <lane>` (the header's service step): the lane pull-request on the pull_request route and full on
# every other. The program reads the checkout from its working directory, which `bazel run` would
# set to its runfiles, so the step builds it and runs it from the checkout's root.
browser_identities() {
  local lane=full
  [ "$(field route)" != pull_request ] || lane=pull-request
  local root files program lines
  bazel build --config=ci //tools/bazelci/cmd/runtime-inputs ||
    fail "building //tools/bazelci/cmd/runtime-inputs failed, so the browser shards' runtime inputs are unknown"
  root=$(bazel info --config=ci execution_root) || fail "reading the execution root for runtime-inputs failed"
  files=$(bazel cquery --config=ci --output=files //tools/bazelci/cmd/runtime-inputs) ||
    fail "reading the output of //tools/bazelci/cmd/runtime-inputs failed"
  program=$root/$files
  lines=$("$program" browser "$lane") ||
    fail "runtime-inputs browser $lane failed (its error is above), so the browser shards' runtime inputs are unknown"
  local want='^LEGION_SERVICE_IMAGES=[^[:space:]]+'$'\n''LEGION_SERVICE_SETTINGS=[^[:space:]]+$'
  [[ $lines =~ $want ]] ||
    fail "runtime-inputs browser $lane printed \"$lines\", not the two assignments LEGION_SERVICE_IMAGES=<identity> and LEGION_SERVICE_SETTINGS=<identity>"
  sed 's/^/test:ci --test_env=/' <<<"$lines" > "$rc"
  echo "ci-leg: $job leg $leg: the browser runtime inputs of the $lane lane are this leg's service identities"
}

cmd_service() {
  [ ! -e "$rc" ] || fail "$rc exists already; the service step writes it once"
  # test-browser's container, which every test of that job runs in (its image, and the options it
  # runs with), is the one service whose identity every test of the leg takes; a host job runs in
  # none. The job's services are not passed: a test that reads one is external, so it executes
  # whatever its key holds, and giving their identities to every test would re-key the leg's
  # cacheable tests, which read none of them, at each change of their image or settings.
  local images='{}' settings='{}'
  if [ "$job" = test-browser ]; then
    [ -n "${BROWSER_IMAGE:-}" ] ||
      fail "BROWSER_IMAGE is unset: every test of a test-browser leg runs in the job's container, whose image and options key them"
    images=$(jq -cn --arg image "$BROWSER_IMAGE" '{container: $image}')
    settings=$(jq -cn --arg options "${BROWSER_CONTAINER_OPTIONS:-}" '{container: {options: $options}}')
  fi
  if [ "$job" = test-browser ] && [ "$playwright" = true ]; then
    browser_identities
  else
    bazel run --config=ci //tools/bazelci/cmd/runtime-inputs -- services \
      --images-json "$images" --settings-json "$settings" --bazelrc "$rc"
    [ -s "$rc" ] || fail "runtime-inputs services wrote no $rc"
  fi
  # A cacheable test runs with one constant PATH (.bazelrc): it runs a declared tool's program only
  # as that declared tool, keyed by its pin, and the image's copies of those programs refuse there
  # (the job's undeclared-tools step); the image's other programs key no test. The container is
  # keyed by the command above (a Playwright browser leg's by `runtime-inputs browser <lane>`, its
  # container's image and options, prepared contracts, tools and PostgreSQL server, so the
  # cacheable shards key them), a tool a test finds through a LEGION_TEST_* path by that path (its
  # install names the pinned bytes, and only the targets that read it inherit it), and target
  # data, declared tools, arguments and execution configuration by Bazel itself. Do not hash the
  # caller: an unrelated workflow comment is not a runtime dependency. Uncovered host,
  # Docker/kernel and job-service inputs keep their targets external.
  local lines=()
  if [ "$job" = test-arm64 ]; then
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

# machine_line: one line of what the runner has left: its available memory, the swap in use, the
# root file system's free disk, the one-minute load and the three largest processes by resident
# memory, each with what it belongs to where that is readable: the Bazel test it runs under
# (TEST_TARGET, which Bazel sets in a test's environment, read from the process or the nearest
# ancestor that carries it, since a test's own go runs its compiles through processes of its own)
# and, for a Go compiler, the package it compiles (its -p), so a compile Bazel runs and one a
# test's host go runs are told apart.
machine_line() {
  local memory swap disk load largest="" pid rss comm target package where
  if [ -n "${CI_LEG_MACHINE_SNAPSHOT:-}" ]; then
    # A deterministic reading for the unit test, so this diagnostic's format is a control that does
    # not depend on whatever processes share the host: the file's first line is
    # "available-memory-kB swap-used-kB free-disk-kB load" and each further line is the
    # tab-separated resident kB, name and where-annotation of one of the largest processes.
    { read -r memory swap disk load
      while IFS=$'\t' read -r rss comm where || [ -n "$rss" ]; do
        where=${where//$'\n'/ }
        largest+="${largest:+, }$comm $((rss / 1024)) MB${where:+ ($where)}"
      done
    } < "$CI_LEG_MACHINE_SNAPSHOT"
  else
    memory=$(awk '/^MemAvailable:/ { print $2 }' /proc/meminfo)
    swap=$(awk '/^SwapTotal:/ { total = $2 } /^SwapFree:/ { free = $2 } END { print total - free }' /proc/meminfo)
    disk=$(df -Pk / | awk 'NR == 2 { print $4 }')
    load=$(cut -d ' ' -f 1 /proc/loadavg)
    while read -r pid rss comm; do
      target=$(test_target_of "$pid")
      package=""
      if [ "$comm" = compile ]; then
        package=$(awk -v RS='\0' 'next_is_package { print; exit } $0 == "-p" { next_is_package = 1 }' "/proc/$pid/cmdline" 2> /dev/null) || package=""
      fi
      where="${package:+$package}${package:+${target:+ in }}${target}"
      # A process that shares the host can carry any TEST_TARGET, so keep this diagnostic one line.
      where=${where//$'\n'/ }
      largest+="${largest:+, }$comm $((rss / 1024)) MB${where:+ ($where)}"
    done < <(ps -eo pid=,rss=,comm= --sort=-rss | head -n 3)
  fi
  echo "ci-leg: machine $(date -u +%H:%M:%SZ): available memory ${memory:-unknown} kB, swap used ${swap:-unknown} kB, free disk ${disk:-unknown} kB, load ${load:-unknown}; largest: ${largest:-unknown}"
}

# test_target_of <pid>: the TEST_TARGET of the process or of the nearest ancestor that carries one,
# empty where none does. It reads at most eight ancestors, which covers a test's go, its tool and
# the shells between, and stops at pid 1.
test_target_of() {
  local pid=$1 target
  for _ in $(seq 8); do
    [ -n "$pid" ] && [ "$pid" != 0 ] && [ "$pid" != 1 ] || return 0
    target=$(awk -v RS='\0' 'sub(/^TEST_TARGET=/, "") { print; exit }' "/proc/$pid/environ" 2> /dev/null) || target=""
    if [ -n "$target" ]; then
      printf '%s' "$target"
      return 0
    fi
    pid=$(awk '/^PPid:/ { print $2 }' "/proc/$pid/status" 2> /dev/null) || return 0
  done
}

# go_ledger <run> <the labels file the run requests>: the run's Go ledger before Bazel starts,
# which leg-evidence.sh writes (its ledger form) and its evidence form completes.
go_ledger() {
  bash "$script_dir/leg-evidence.sh" ledger "$job" "$leg" "$1" "$2"
}

# cmd_evidence <run>: leg-evidence.sh, which keeps the run's evidence and the rest of its Go
# ledger, and its status.
cmd_evidence() {
  local status=0
  bash "$script_dir/leg-evidence.sh" "$job" "$leg" "$1" || status=$?
  exit "$status"
}

# server_failure <output base>: after the ordinary run exits 33 or 37, Bazel's out-of-memory and
# internal-error codes. Its client exits 37 where the server ends the command's stream without an
# exit code, printing "Server terminated abruptly" (blaze.cc in Bazel 8.9.0); grpc-java ends the
# stream so when the server throws a java.lang.Error while sending the client output ("Server
# sendMessage() failed with Error", ServerCallImpl in grpc-java 1.66.0, Bazel's). Only the server's
# own logs name that Error. So this stops the server where it still runs, then keeps in
# leg/ordinary/server/ its jvm.out, the last 2,000 lines of its java.log and the kernel log's
# out-of-memory lines, and prints what of them names a failure. Bazel ends a command only on its
# client's cancel call, which a client that lost its stream never sends, so the command kept running
# its tests and held the output base's lock, and the verdict step's Bazel command waited for it
# until the job ended (test-arm64 leg 4 of run 50075428433). Its BEP is the evidence that remains.
server_failure() {
  local base=$1 dir="$legdir/ordinary/server" pid='' cmdline='' waited
  mkdir -p "$dir"
  if [ -z "$base" ] || [ ! -d "$base/server" ]; then
    echo "ci-leg: $job leg $leg: UNKNOWN: no output base was read, so the server is not stopped and its logs are not kept" >&2
  else
    [ -r "$base/server/server.pid.txt" ] && pid=$(< "$base/server/server.pid.txt") || true
    # The pid file may outlive its server and its pid be reused: only a process whose command line
    # names this output base is this server.
    [[ "$pid" =~ ^[0-9]+$ ]] && cmdline=$(tr '\0' ' ' < "/proc/$pid/cmdline" 2> /dev/null) || true
    if [ -n "$cmdline" ] && [[ "$cmdline" == *"$base"* ]]; then
      echo "ci-leg: $job leg $leg: the server (pid $pid) still runs the command its client left; stopping it"
      kill -TERM "$pid" 2> /dev/null || true
      for waited in $(seq 1 20); do
        [ -e "/proc/$pid" ] || break
        if [ "$waited" -eq 10 ]; then kill -KILL "$pid" 2> /dev/null || true; fi
        sleep 1
      done
      if [ -e "/proc/$pid" ]; then echo "ci-leg: $job leg $leg: the server (pid $pid) still runs after SIGKILL" >&2; fi
    else
      echo "ci-leg: $job leg $leg: the server no longer runs"
    fi
    cp "$base/server/jvm.out" "$dir/jvm.out" 2> /dev/null ||
      echo "ci-leg: $job leg $leg: UNKNOWN: $base/server/jvm.out was not readable" >&2
    tail -n 2000 "$base/java.log" > "$dir/java.log.tail" 2> /dev/null ||
      echo "ci-leg: $job leg $leg: UNKNOWN: $base/java.log was not readable" >&2
  fi
  # The kernel log needs root on the hosted runners; a read that fails is no reading, never a clean one.
  local kernel
  if kernel=$(sudo -n dmesg 2> /dev/null) || kernel=$(dmesg 2> /dev/null); then
    grep -i -E 'oom|killed process' <<< "$kernel" > "$dir/kernel-oom.txt" || true
    echo "ci-leg: $job leg $leg: the kernel log holds $(grep -c . "$dir/kernel-oom.txt" || true) out-of-memory line(s)"
  else
    echo "UNKNOWN: the kernel log was not readable" > "$dir/kernel-oom.txt"
    echo "ci-leg: $job leg $leg: UNKNOWN: the kernel log was not readable" >&2
  fi
  local file
  for file in jvm.out java.log.tail kernel-oom.txt; do
    [ -s "$dir/$file" ] || continue
    echo "ci-leg: $job leg $leg: the last lines of $file that name a failure:"
    grep -i -E 'error|exception|outofmemory|killed|terminat|crash' "$dir/$file" | tail -n 40 || true
  done
}

# forward_cut <event>: the ordinary step's trap, for the leg's own deadline (`deadline`, the
# SIGUSR1 its timer sends this shell) and for SIGINT and SIGTERM, which the runner sends the step's
# shell at the step's limit on a host leg and on the run's cancel. It notes the event in
# cmd_ordinary's `cut` and sends the Bazel client, `pid`, a SIGINT for each of the first two events
# only: each of those only cancels the build, and a third would make the client kill its server
# hard, which would leave the verdict step no server to run its reader.
forward_cut() {
  cut="${cut:+$cut, then }$1"
  if [ "$signals" -lt 2 ]; then
    signals=$((signals + 1))
    kill -INT "$pid" 2> /dev/null || true
  fi
}

# end_left_server <status>: after an ordinary run that ended with no cut and not 0, ends the leg's
# Bazel server when it still runs a command no client waits for. A client that lost its server
# ("Server terminated abruptly", exit 37) can leave the server running the command, and then every
# later Bazel call on that server, the verdict's, the failed targets' and the graph checks', waits
# for its lock with no bound. A call with --noblock_for_lock tells a held lock apart (Bazel exits
# 9). The server's output base is read from the run's BEP (its workspace event's localExecRoot,
# <output base>/execroot/<name>), since a Bazel call that asked for it would wait for the lock; the
# server's pid is the one that output base records, and the process is ended only while its
# command line names that output base. The steps after this one start a new server.
end_left_server() {
  local status=$1 probe=0 root base server_pid cmdline group waited=0
  bazel --bazelrc="$rc" --noblock_for_lock info --config=ci release > /dev/null 2>&1 || probe=$?
  [ "$probe" -eq 9 ] || return 0
  # The workspace event comes early, so a BEP the lost client cut short still holds it; jq's error on
  # a line cut short after it does not drop the line it printed.
  root=$(jq -r 'select(.workspaceInfo) | .workspaceInfo.localExecRoot // empty' "$legdir/ordinary/bep.json" 2> /dev/null | head -n 1 || true)
  base=${root%/execroot/*}
  if [ -z "$root" ] || [ "$base" = "$root" ]; then
    echo "::warning::ci-leg: $job leg $leg: the ordinary run exited $status and Bazel's server still holds a command's lock, but the run's BEP names no execution root to find that server by; the steps after this one meet the held lock" >&2
    return 0
  fi
  server_pid=$(cat "$base/server/server.pid.txt" 2> /dev/null) || server_pid=
  cmdline=
  if [[ $server_pid =~ ^[0-9]+$ ]]; then
    cmdline=$(cat "/proc/$server_pid/cmdline" 2> /dev/null | tr '\0' ' ' || true)
  fi
  if [[ $cmdline != *"$base"* ]]; then
    echo "::warning::ci-leg: $job leg $leg: the ordinary run exited $status and Bazel's server still holds a command's lock, but $base/server/server.pid.txt names no live server of that output base; the steps after this one meet the held lock" >&2
    return 0
  fi
  # Bazel's server leads its own process group, and Bazel ends a stale one by that group
  # (killpg); a process that leads no group is signalled alone.
  # /proc/<pid>/stat holds the command name in parentheses, which may hold spaces; the process
  # group is the third field after it (state, parent, group).
  local stat fields
  group=$server_pid
  stat=$(cat "/proc/$server_pid/stat" 2> /dev/null) || stat=
  read -r -a fields <<< "${stat##*) }"
  if [ "${fields[2]:-}" = "$server_pid" ]; then
    group=-$server_pid
  fi
  kill -TERM -- "$group" 2> /dev/null || true
  while kill -0 "$server_pid" 2> /dev/null && [ "$waited" -lt 100 ]; do
    sleep 0.1
    waited=$((waited + 1))
  done
  if kill -0 "$server_pid" 2> /dev/null; then
    kill -KILL -- "$group" 2> /dev/null || true
  fi
  echo "ci-leg: $job leg $leg: the ordinary run exited $status while Bazel's server (pid $server_pid) still ran a command no client waited for; ended that server, so the steps after this one start a new one"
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
  # The leg's own deadline, CI_LEG_DEADLINE_MARGIN_SECONDS (60) before the step's limit, from this
  # shell's start (SECONDS), which is the step's: the step runs this script with exec. In a job
  # container (test-browser) the runner's signal at the step's limit reaches only the host's
  # docker exec client, which passes no signal in, so this deadline is what stops Bazel there.
  local step_minutes margin=${CI_LEG_DEADLINE_MARGIN_SECONDS:-60} remaining
  step_minutes=$(jq -r --arg job "$job" --arg leg "$leg" '.legs[$job][$leg].step_minutes // "missing"' "$manifest")
  [[ $step_minutes =~ ^[0-9]+$ ]] && [ "$step_minutes" -ge 2 ] ||
    fail "the selection manifest gives $job leg $leg the test step limit $step_minutes; want whole minutes, at least 2 (targets.py's step_minutes)"
  [[ $margin =~ ^[0-9]+$ ]] || fail "CI_LEG_DEADLINE_MARGIN_SECONDS is $margin; want whole seconds"
  go_ledger ordinary "$part"
  # Read now, while no command holds the output base: after a server error its server may still hold
  # it (server_failure).
  local base
  base=$(bazel --bazelrc="$rc" info --config=ci output_base) || base=
  # A line of the machine as the run starts and every 15 s while it lasts, in this step's own log,
  # which GitHub keeps as the step writes it: when a hosted runner is lost mid-run, no later step of
  # the job runs, and these lines are the only reading of what the runner had left before it went.
  machine_line || true
  # The sleep holds none of the step's output open, so a caller that reads this step's output to
  # its end is not held until the sleep after the kill ends; and the kill ends the sleep too, so a
  # cut step leaves no process of its own behind.
  (
    nap=''
    trap '[ -z "$nap" ] || { kill "$nap"; wait "$nap"; } 2> /dev/null; exit 0' TERM
    while :; do
      sleep "${CI_LEG_MACHINE_SECONDS:-15}" < /dev/null > /dev/null 2>&1 &
      nap=$!
      wait "$nap" || exit 0
      machine_line || true
    done
  ) &
  local watch=$! status=0 started=$SECONDS pid last signals=0 cut='' timer
  # Each test's cores and memory every 2 s, which the leg's artifact keeps: the test-times table
  # takes each test's cores from them (tools/bazelci/cmd/test-times), and the targets job reserves
  # at least those when it packs legs.
  python3 "$script_dir/proc_sampler.py" "$legdir/ordinary/proc-samples.jsonl" < /dev/null > /dev/null 2>&1 &
  local sampler=$!
  # One command, never restarted: a restart after a lost input truncates the BEP file, so a test
  # that failed before it would leave no trace; build:ci --rewind_lost_inputs recovers the input.
  # A subshell's exec starts the client with this shell's own dispositions, where a background
  # simple command would start it with SIGINT ignored.
  (exec bazel --bazelrc="$rc" test --config=ci "${fresh[@]}" --experimental_remote_cache_eviction_retries=0 \
    --build_event_json_file="$legdir/ordinary/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs --target_pattern_file="$part") &
  pid=$!
  trap 'forward_cut SIGINT' INT
  trap 'forward_cut SIGTERM' TERM
  trap 'forward_cut deadline' USR1
  # The timer: its sleep holds none of the step's output, and it ends with its sleep when stopped.
  remaining=$((step_minutes * 60 - margin - SECONDS))
  (
    nap=''
    trap '[ -z "$nap" ] || { kill "$nap"; wait "$nap"; } 2> /dev/null; exit 0' TERM
    if [ "$remaining" -gt 0 ]; then
      sleep "$remaining" &
      nap=$!
      wait "$nap" || exit 0
    fi
    kill -USR1 "$$" 2> /dev/null || true
  ) < /dev/null > /dev/null 2>&1 &
  timer=$!
  # A wait a trap interrupts returns 128 and the signal's number; wait again while the client runs,
  # then once more for the client's own exit, which bash keeps for a reaped child.
  while :; do
    status=0
    wait "$pid" || status=$?
    kill -0 "$pid" 2> /dev/null || break
  done
  last=0
  wait "$pid" || last=$?
  status=$last
  local wall=$((SECONDS - started))
  # The client has ended, so a SIGUSR1 still on its way is no cut: the trap goes first, then the
  # timer, the watch and the sampler are ended and reaped. A kill of this shell ends them with it.
  trap '' USR1
  kill "$timer" "$watch" "$sampler" 2> /dev/null || true
  wait "$timer" 2> /dev/null || true
  wait "$watch" 2> /dev/null || true
  wait "$sampler" 2> /dev/null || true
  case "$status" in
    33 | 37) server_failure "$base" ;;
  esac
  local why='' named="the leg's deadline"
  case "$cut" in
    '') ;;
    deadline*) why="$named, $margin s before the step's limit${cut#deadline}" ;;
    *) why="the step was signalled (${cut//deadline/$named}) at the step's limit or the run's cancel" ;;
  esac
  # 130 and 143 are written only beside the word cut: a client that ended on a signal, forwarded
  # by this shell or not, left an incomplete run.
  if [ -n "$cut" ]; then
    printf '%s cut: %s, and Bazel was interrupted\n' "$status" "$why" > "$legdir/ordinary/status"
  elif [ "$status" -eq 130 ] || [ "$status" -eq 143 ]; then
    printf '%s cut: the Bazel client ended on a signal this step did not forward\n' "$status" \
      > "$legdir/ordinary/status"
  else
    printf '%s\n' "$status" > "$legdir/ordinary/status"
  fi
  # The verdict step compares uncached attempt work with this wall time.
  printf '%s\n' "$wall" > "$legdir/ordinary/wall-seconds"
  # After the run's records are written, so neither waits on it nor counts it.
  [ -n "$cut" ] || [ "$status" -eq 0 ] || end_left_server "$status"
  echo "ci-leg: $job leg $leg: the ordinary run exited $status; the verdict step judges its BEP"
  case "$cut" in
    '') ;;
    deadline*)
      echo "::error::ci-leg: $job leg $leg: the ordinary run was cut at $why; its evidence, upload and verdict steps still run, after the daily pair's step on a run that owes it, which has a limit of its own" >&2
      exit 1
      ;;
    *)
      echo "::error::ci-leg: $job leg $leg: the ordinary run was cut: $why; after the step's limit its evidence, upload and verdict steps run, and on a cancelled run they skip" >&2
      exit 1
      ;;
  esac
}

cmd_daily() {
  mkdir -p "$legdir/daily"
  frozen_rc
  if [ "${#daily[@]}" -eq 0 ]; then
    jq -n --arg leg "$job-$leg" --arg part "$part" \
      '{leg: $leg, part: $part, labels: $ARGS.positional, comparison: "none owed: the daily set is empty, each label tagged external or withheld (the manifest says why)"}' \
      --args "${labels[@]}" > "$legdir/daily/empty"
    echo "ci-leg: $job leg $leg: the daily set is empty, so no run from nothing and no comparison"
    return 0
  fi
  printf '%s\n' "${daily[@]}" > "$legdir/daily/set.txt"
  mkdir -p "$legdir/fresh" "$fresh_base"
  go_ledger fresh "$legdir/daily/set.txt"
  echo "ci-leg: $job leg $leg: running ${#daily[@]} target(s) from nothing in $fresh_base (${#labels[@]} in the part; the rest are tagged external or withheld)"
  local status=0
  bazel --output_base="$fresh_base" --bazelrc="$rc" test --config=ci "${FROM_NOTHING[@]}" \
    --build_event_json_file="$legdir/fresh/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs --target_pattern_file="$legdir/daily/set.txt" || status=$?
  printf '%s\n' "$status" > "$legdir/fresh/status"
  # Its server holds memory the steps after it need.
  bazel --output_base="$fresh_base" --bazelrc="$rc" shutdown || true
  local evidence=0
  bash "$script_dir/leg-evidence.sh" "$job" "$leg" fresh || evidence=$?
  local targets=() label
  for label in "${daily[@]}"; do
    targets+=(--target "$label")
  done
  status=0
  # --noblock_for_lock, as in judge: a lock held on the leg's server here is the ordinary run's command.
  bazel --bazelrc="$rc" --noblock_for_lock run --config=ci //tools/bazelci/cmd/bazel-cache -- daily \
    --cached-bep "$legdir/ordinary/bep.json" --fresh-bep "$legdir/fresh/bep.json" \
    --suite "$job-$leg" "${targets[@]}" --artifacts "$legdir/daily" > "$legdir/daily/comparison.txt" || status=$?
  printf '%s\n' "$status" > "$legdir/daily/status"
  cat "$legdir/daily/comparison.txt"
  echo "ci-leg: $job leg $leg: the run from nothing exited $(< "$legdir/fresh/status") and the comparator $status; the verdict step judges both"
  if [ -s "$legdir/fresh/cache-hits.txt" ]; then
    echo "ci-leg: $job leg $leg: a cache served the run from nothing: $(paste -sd ';' "$legdir/fresh/cache-hits.txt")"
  fi
  [ "$evidence" -eq 0 ] || fail "keeping the fresh run's evidence failed with status $evidence (leg-evidence.sh, with its Go ledger)"
}

problems=()
problem() {
  echo "::error::ci-leg: $job leg $leg: $*" >&2
  problems+=("$*")
}

# Report the work from the verdict's canonical BEP read beside the test step's wall time.
report_ordinary_work() {
  local actual=$1 predicted wall=unknown
  predicted=$(jq -r --arg job "$job" --arg leg "$leg" '.legs[$job][$leg].predicted_test_seconds // "unknown"' "$manifest")
  if [ -f "$legdir/ordinary/wall-seconds" ]; then
    wall=$(< "$legdir/ordinary/wall-seconds")
  fi
  echo "ci-leg: $job leg $leg: predicted test time $predicted s; actual executed test work $actual s; ordinary wall $wall s (the predicted time has the leg's tests at once up to its runner; test work is uncached execution summed across tests)"
}

# judge <run> <requested labels file>: reads bazel-cache verdict's judgment of leg/<run>/bep.json
# over the labels, kept as leg/<run>/verdict.json, and names each reason it is not a pass.
judge() {
  local run=$1 requested=$2
  local bep=$legdir/$run/bep.json verdict=$legdir/$run/verdict.json
  if [ ! -f "$bep" ]; then
    problem "a non-empty part whose $run run left no BEP: $bep is missing"
    if [ "$run" = ordinary ]; then report_ordinary_work unknown; fi
    return 0
  fi
  local status=0
  # Nothing else in this step runs Bazel on the leg's server, so a lock held here is the ordinary
  # run's command, whose client lost its server and was not ended by end_left_server, or which a
  # client that outlived its step still runs. A read that waited for that lock would wait with no
  # bound, so --noblock_for_lock makes Bazel exit 9 at once (.github/ci-notes/ci-job-test-arm64.md).
  bazel --bazelrc="$rc" --noblock_for_lock run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test \
    --requested "$requested" "$bep" > "$verdict" || status=$?
  if [ "$status" -eq 9 ]; then
    problem "the verdict reader did not run: the leg's Bazel server still runs another command (Bazel exited 9 under --noblock_for_lock), the ordinary run's, whose client lost its server or outlived its step; the $run run's BEP is not judged"
    if [ "$run" = ordinary ]; then report_ordinary_work unknown; fi
    return 0
  fi
  if [ "$status" -ne 0 ]; then
    problem "the verdict reader failed on the $run run's BEP: it exited $status"
    if [ "$run" = ordinary ]; then report_ordinary_work unknown; fi
    return 0
  fi
  if ! jq -e 'type == "object" and (.outcome | type) == "string" and (.targets | type) == "array"' "$verdict" > /dev/null 2>&1; then
    problem "the verdict reader printed no judgment of the $run run: $(head -c 300 "$verdict")"
    if [ "$run" = ordinary ]; then report_ordinary_work unknown; fi
    return 0
  fi
  if [ "$run" = ordinary ]; then
    local actual
    actual=$(jq -r '
      if (.test_work.seconds | type) != "number" then "unknown"
      elif .test_work.complete == true then (.test_work.seconds | tostring)
      else ((.test_work.seconds | tostring) + " (partial BEP)") end
    ' "$verdict")
    report_ordinary_work "$actual"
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
  local owed=false
  case "${CI_DAILY_PAIR:-}" in
    true) owed=true ;;
    '' | false) ;;
    *) fail "CI_DAILY_PAIR is $CI_DAILY_PAIR; want true, false or empty" ;;
  esac
  if [ -d "$legdir/daily" ] || [ "$owed" = true ]; then
    if [ -f "$legdir/daily/empty" ]; then
      echo "ci-leg: $job leg $leg: no daily comparison owed ($legdir/daily/empty)"
    elif [ ! -f "$legdir/daily/set.txt" ]; then
      problem "a daily pair is owed and the daily step left neither $legdir/daily/empty nor its set $legdir/daily/set.txt"
    else
      judge fresh "$legdir/daily/set.txt"
      if [ ! -f "$legdir/fresh/cache-hits.txt" ]; then
        problem "the daily step left no record of the caches that served its run from nothing ($legdir/fresh/cache-hits.txt)"
      else
        local hit
        while IFS= read -r hit; do
          [ -z "$hit" ] || problem "the run from nothing is no run from nothing: $hit"
        done < "$legdir/fresh/cache-hits.txt"
      fi
      local compared=missing
      if [ -f "$legdir/daily/status" ]; then
        compared=$(< "$legdir/daily/status")
      fi
      if [ "$compared" = 9 ]; then
        problem "the daily comparator did not run: the leg's Bazel server still ran another command (Bazel exited 9 under --noblock_for_lock)"
      elif [ "$compared" != 0 ]; then
        problem "the daily comparator's status is $compared, not 0 ($legdir/daily/comparison.txt)"
      fi
    fi
  fi
  if [ "${#problems[@]}" -gt 0 ]; then
    echo "ci-leg: $job leg $leg: FAIL, ${#problems[@]} reason(s) above" >&2
    exit 1
  fi
  echo "ci-leg: $job leg $leg: PASS, every label of its part PASS and complete"
}

cmd_failed_targets() {
  local status=0
  bash "$script_dir/leg-failed-targets.sh" "$job" "$leg" "$rc" || status=$?
  exit "$status"
}
# The tools ci.yaml installs at a path a test reads from a variable, never on PATH, each as
# <restores output>=<the variable its tests declare in env_inherit>.
VARIABLE_TOOLS=(uv=LEGION_TEST_UV docker-plugin=ENVOY_INFRA_DOCKER_PLUGIN)

cmd_restores() {
  local empty=false infra=false envoy_test=false label pair tool variable wanted name tools=()
  # A part with no label skips the leg's setup, unless its entry says docker: then the leg sets up
  # to run the test Docker's canary, its one step of a test, and its empty part runs no test.
  [ "${#labels[@]}" -gt 0 ] || [ "$docker" = true ] || empty=true
  if [ "$job" = test-x86_64 ] && [ "${#labels[@]}" -gt 0 ]; then
    envoy_test=true
  fi
  for label in "${labels[@]}"; do
    case "$label" in
      //packages/envoy/infra/host:host_pulumilive_test) infra=true ;;
      //packages/envoy/cmd/dispatch-readme-guard:readme_guard) envoy_test=true ;;
    esac
  done
  echo "empty=$empty" >> "${GITHUB_OUTPUT:?ci-leg: restores writes its outputs to GITHUB_OUTPUT, which is unset}"
  echo "go-envoy-infra=$infra" >> "$GITHUB_OUTPUT"
  echo "go-envoy-test=$envoy_test" >> "$GITHUB_OUTPUT"
  echo "dispatch-build-cache=$dispatch_build_cache" >> "$GITHUB_OUTPUT"
  for pair in "${VARIABLE_TOOLS[@]}"; do
    tool=${pair%%=*} variable=${pair#*=} wanted=false
    for name in "${inherited[@]}"; do
      [ "$name" != "$variable" ] || wanted=true
    done
    echo "$tool=$wanted" >> "$GITHUB_OUTPUT"
    tools+=("$tool=$wanted")
  done
  echo "docker=$docker" >> "$GITHUB_OUTPUT"
  if [ "$empty" = true ]; then
    echo "ci-leg: $job leg $leg: an empty part, so the leg skips its restores, installs and setup (empty=true)"
  elif [ "${#labels[@]}" -eq 0 ]; then
    echo "ci-leg: $job leg $leg: an empty part whose entry says docker, so the leg sets up and runs the test Docker's canary (empty=false)"
  fi
  echo "ci-leg: $job leg $leg: empty=$empty go-envoy-infra=$infra go-envoy-test=$envoy_test docker=$docker ${tools[*]}"
}

# A step of its own, so the merge bot restarts a run whose download of the archive failed instead
# of counting it against the change (staging_recovery.go). env_inherit, not an attr query of the
# part: a timed service test inherits its service's variables. Oh My Pi has a linux-x64 build alone.
cmd_omp() {
  if [ "$job" = test-x86_64 ] && inherits LEGION_TEST_OMP; then
    prepare_omp
  else
    echo "ci-leg: $job leg $leg: no test of the part reads LEGION_TEST_OMP here, so no Oh My Pi is laid out"
  fi
}

# evidence validates no manifest: it keeps what a run left, whatever happened before it.
if [ "$command" = evidence ]; then
  cmd_evidence "$4"
fi
validate_selection
export_prepared
case "$command" in
  restores) cmd_restores ;;
  validate) cmd_validate ;;
  verdict) cmd_verdict ;;
  failed-targets) cmd_failed_targets ;;
  *)
    if [ "${#labels[@]}" -eq 0 ]; then
      echo "ci-leg: $job leg $leg: a validated empty part, so $command runs nothing"
      if [ "$command" = ordinary ]; then
        echo "ci-leg: $job leg $leg: predicted test time 0 s; actual executed test work 0 s; ordinary wall 0 s (empty part)"
      fi
      exit 0
    fi
    "cmd_$command"
    ;;
esac
