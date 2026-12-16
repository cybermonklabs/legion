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
#                          dispatch_build_cache, daily: [...]}; daily is the leg's labels tagged
#                          daily-compare, attr(tags, '\bdaily-compare\b', part);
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
# SHA-256 it keeps in leg/runtime.bazelrc.sha256; and, where prepare builds them, natsd,
# fixturebuckets and the listener in $RUNNER_TEMP/envoy-stack-bin. It runs from the checkout's root, whatever directory it
# is called from.
#
# The job's steps call the subcommands in this order (every job condition of ci.yaml reads only
# the event; the step conditions read what restores writes, and the script decides the rest):
#
#   restores  Validates the manifest and reads the part, after its download and before any
#             restore, and appends to $GITHUB_OUTPUT: empty=true where the part holds no label, a
#             class that selected nothing (targets.py gives such a class one leg, since GitHub
#             fails a job whose matrix has no row), else empty=false, so an empty leg skips every
#             restore, install and setup step and runs only this script's steps; go-envoy-infra=true
#             where it holds a test of the infra module (a label under //packages/envoy/infra), else
#             go-envoy-infra=false, so the leg restores that 1.2 GB entry only where a test reads
#             it; and dispatch-build-cache, the entry's fact. A leg number the manifest does not
#             hold fails here, first, as validate says. It runs no Bazel command.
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
#             ENVOY_SMOKE_IMAGE or ENVOY_SMOKE_HELD_PORT_IMAGE (the same query), the listener
#             image, built in this leg by its Bazel image target //packages/envoy:smoke_image
#             (with --nocache_test_results: a cached result would load no image into this
#             runner's Docker), and the held-port image built on it by its own image target,
#             //packages/envoy/infra/host/heldportwrapper:heldport_image, where needed;
#             targets.py puts every such test in test-x86_64's image leg, so one leg of a run
#             builds them, and no other waits for it. Each image target is built here once: both
#             carry ci-shared-image, which every route leaves out of the selection, so a part that
#             holds one, whose ordinary run would build it again, fails the leg by name. The
#             tags are legion-envoy-smoke:<GITHUB_SHA> and legion-envoy-smoke-heldport:<GITHUB_SHA>.
#             A failed build fails the leg by name, and so does a build after which Docker holds
#             no image of the tag, or one whose platform is not linux/amd64, the platform the
#             readers run (`docker image inspect`, its ID and platform). The images are recorded
#             with the tests that read them in leg/images, one `<variable>=<tag> <label>...` line
#             each; every later subcommand exports each recorded variable, so the ordinary and daily
#             runs pass it to the tests that inherit it; where a test of the part inherits LEGION_ENVOY_STACK_BIN
#             (the same query), the Go commands the live stacks start, built by Bazel as
#             //packages/envoy:envoy_stack_binaries and copied once into
#             $RUNNER_TEMP/envoy-stack-bin before any test runs. Each consumer declares the bundle
#             as data, so its bytes affect the test key. The build fails the leg by name on error
#             and is recorded with those tests in leg/envoy-stack, one
#             `LEGION_ENVOY_STACK_BIN=<dir> <label>...` line, which every later subcommand exports
#             as it exports leg/images, so the ordinary and daily runs pass the directory to the
#             tests that inherit it and to no other; where a target of the part, or the inner test
#             of a wrapper it holds, links the daemon API's contract order (x_defs
#             naming STABLE_DAEMON_CONTRACT_ORDER, a bazel query), the whole history of HEAD
#             without its files, fetched once and failing the leg by name when the fetch fails,
#             which scripts/daemon-contract-order.sh reads (origin/main stays the change base);
#             and, for those targets, the stamp daemon-go's merge-order unit gave
#             its run: runtime.bazelrc.d/stamp.bazelrc, two lines, `test:ci --stamp=true` and
#             `test:ci --workspace_status_command=bazel/go/contract-order-status.sh`, which the
#             service step adds to runtime.bazelrc, recorded with those targets in leg/stamp;
#             leg/image-inputs and leg/oci-archive-tests, the part's tests tagged image-inputs
#             (they read the worker image's context repositories) and oci-archive (they build an
#             OCI archive), one label a line, each from a bazel query of the part's tags;
#             where leg/image-inputs names a test, the context repositories' source
#             (.github/ci-notes/ci-caches.md#the-remote-downloader): it builds
#             //packages/daemon:worker_image_contexts_json, the labels of the image's bases and
#             contexts; on the full route it fetches every one of them from its upstream URLs
#             (`bazel fetch --force` into an empty repository cache) and writes no downloader; on
#             every other route it fetches the same way each context repository whose lock file
#             (its rule's lock attribute, read with `bazel mod show_repo`) differs between
#             LEGION_BASE_SHA and HEAD, or every context and base repository with the no-base fact
#             or when the change edits a .bzl file under bazel/oci/, and only then writes
#             runtime.bazelrc.d/remote-downloader.bazelrc, two lines, `test:ci
#             --experimental_remote_downloader=<the last common --remote_cache= of ~/.bazelrc>` and
#             `test:ci --experimental_remote_downloader_propagate_credentials=true`, which the
#             service step adds to runtime.bazelrc. A failed fetch, a git diff that exits neither 0
#             nor 1, and a ~/.bazelrc with no remote cache each fail the leg by name;
#             leg/go-tests, the part's Go tests, one label a line (go_tests: each go_test, and
#             each wrapper whose data holds a ci-inner go_test), whose executed results the
#             evidence step converts to test2json events; and, in a test-x86_64 or test-browser
#             leg, dispatch-e2e-prepare.sh over the leg's entry in the manifest, which makes only
#             the browser preparations its playwright, dispatch_host and docs_chromium facts name,
#             never reading a label, and uses the node_modules already there.
#   service   Writes $RUNNER_TEMP/runtime.bazelrc once, after the leg's services started, as
#             `test:ci --test_env=NAME=value` lines (test:ci, since --config=ci expands .bazelrc's
#             test:ci --test_env=NAME after every plain test line): LEGION_SERVICE_IMAGES and
#             LEGION_SERVICE_SETTINGS from `runtime-inputs services` over CI_LEG_SERVICES_JSON
#             (toJSON(job.services)), with pg-stat-statements added on each nonempty arm64 leg,
#             and the optional CI_LEG_SERVICE_IMAGES_JSON and CI_LEG_SERVICE_SETTINGS_JSON
#             (services the job starts itself); in a test-browser leg whose entry says playwright
#             (a Dispatch Playwright target, which starts the service "dispatch-browser" in the
#             browser container), the two identities of `runtime-inputs browser <lane>` in their
#             place instead: the bytes those targets run that no target declares (the contracts
#             bundle prepare built, the generated API types and OpenAPI document, the leg's tools,
#             the container's image and options from BROWSER_IMAGE and BROWSER_CONTAINER_OPTIONS,
#             and its PostgreSQL server), as main's dispatch-browser workflow declared them before
#             each shard, the lane pull-request on the pull_request route and full on every other,
#             built and run from the checkout's root, which it reads, so they enter the shards'
#             keys; a browser job starts no service container, and one given services there is
#             refused, as the browser identities hold none; a failed run, or an output other than
#             the two assignments, fails the leg by name; in a test-arm64 leg,
#             GOCACHE at the one fixed path the go-daemon restore fills; then every
#             line of $RUNNER_TEMP/runtime.bazelrc.d/*.bazelrc, which a step before this one may
#             write. Each further line must be a `test:ci --<option>=<value>` line; none may name
#             LEGION_RUN_FUZZ_ITERS or LEGION_KEPT_PROPERTY_RUNS, which reach their targets from the
#             test steps' environment alone, and no --test_env name may be set twice. Then it makes
#             the file read-only and records its SHA-256 in leg/runtime.bazelrc.sha256.
#   ordinary  The ordinary run: `bazel --bazelrc=$RUNNER_TEMP/runtime.bazelrc test --config=ci` over
#             the part, its BEP in leg/ordinary/bep.json, with file:// paths for leg-evidence.sh and
#             unzipped test outputs, and --nocache_test_results where CI_LEG_FRESH is true (a fresh
#             named-job dispatch). A lost remote-cache input is recovered inside that one command
#             (.bazelrc's build:ci --rewind_lost_inputs), and Bazel's restart of the whole command
#             after one is off (--experimental_remote_cache_eviction_retries=0), since each restart
#             truncates the BEP file and would erase a test that failed before it. Where
#             leg/oci-archive-tests names a test, it also writes the run's compact execution log,
#             leg/ordinary/execution-log.binpb.zst, which the evidence step reads. It records
#             Bazel's exit status in leg/ordinary/status and itself succeeds: the verdict judges
#             the run. Before Bazel starts, `leg-evidence.sh ledger` writes the run's pre-execution
#             Go ledger, which .github/scripts/go_cpu_record.py (bazel_cache_evidence) reads, under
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
#             validated empty part) has no ledger, and gets none. For the ordinary run of a leg
#             whose leg/oci-archive-tests names a test, it then keeps Bazel's own record of each
#             image archive: `bazel-cache spawns --mnemonic OciArchive` over leg/ordinary, which
#             prints whether each OciArchive spawn was served, ran or failed, into
#             leg/ordinary/oci-archives.txt and the log, and `df -B1 / $RUNNER_TEMP` into
#             leg/ordinary/disk.txt. A reading that names no OciArchive spawn, or fails, is a
#             warning that says UNKNOWN, never a failure: the verdict judges the tests. It validates
#             no manifest, and exits with leg-evidence.sh's status.
#   daily     The scheduled main run's pair, after the ordinary evidence. It refuses to start when
#             runtime.bazelrc's SHA-256 is not the one the service step recorded. With an empty daily
#             set it writes leg/daily/empty, naming the leg and its part, and runs nothing (the
#             comparator refuses an empty --target list). Else it writes the set to
#             leg/daily/set.txt, runs the fresh run over it (--nocache_test_results
#             --noremote_accept_cached --noremote_upload_local_results; BEP in leg/fresh/bep.json,
#             status in leg/fresh/status; its own Go ledger under leg/fresh/go-test-events/bazel/,
#             the set as its targets.txt), keeps its evidence as evidence does (fresh), and calls the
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
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
usage='usage: ci-leg.sh restores|validate|prepare|service|ordinary|daily|verdict <job> <leg>, or ci-leg.sh evidence <job> <leg> <ordinary|fresh>'
command=${1:-}
case "$command:$#" in
  restores:3 | validate:3 | prepare:3 | service:3 | ordinary:3 | daily:3 | verdict:3 | evidence:4) ;;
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
# labels, daily, bun_checkout, playwright, machine_watch and manifest_sha from them, and exports
# LEGION_BASE_SHA.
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
    and ([.bun_checkout, .playwright, .machine_watch, .dispatch_build_cache] | all(type == "boolean"))' <<<"$entry" > /dev/null 2>&1 ||
    fail "malformed entry for $job leg $leg in the selection manifest: want the label lists labels and daily and the booleans bun_checkout, playwright, machine_watch and dispatch_build_cache, got $entry"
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
  # merge bot's group route (a staging or a merge group's final tree, which merge members as a
  # group does).
  if [ "$GITHUB_EVENT_NAME" = merge_group ] ||
     { [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ "${GITHUB_REF:-}" = refs/heads/main ]; } ||
     { [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ "$(field route)" = group ] &&
       [[ ${GITHUB_REF:-} == refs/heads/automation/merge-bot/* || ${GITHUB_REF:-} == refs/heads/gh-readonly-queue/main/* ]]; }; then
    export REGISTRY_MODE=merged-range
  fi
  if [ -n "${LEGION_BASE_SHA:-}" ]; then
    export REGISTRY_BASE_SHA="$LEGION_BASE_SHA"
  fi
  local pin runtime_id
  for pin in .bazelrc .github/ci-images.yaml .github/ci-tools.yaml; do
    [ -f "$pin" ] || fail "$pin is missing: it is part of the test runtime identity"
  done
  runtime_id=$({ sha256sum -- .github/ci-images.yaml .github/ci-tools.yaml; grep -Ev '^[[:space:]]*(#|$)' .bazelrc || true; } | sha256sum)
  export LEGION_TEST_RUNTIME_ID="${runtime_id%% *}"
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
  # The listener image, which is also the base of the held-port image: built here, in the one leg
  # whose part holds its readers, and only here. A cached result of its image target would load
  # no image. Both image targets carry ci-shared-image, which no route selects, so a part holding
  # one would build it twice: once here and once in the ordinary run.
  local image
  for image in "$SMOKE_IMAGE_TARGET" "$HELD_PORT_IMAGE_TARGET"; do
    ! holds "$image" ||
      fail "the part holds $image, an image target this step builds for the tests that read its image, so the ordinary run would build it again: tag it ci-shared-image, which targets.py leaves out of every selection"
  done
  local smoke held_port readers
  smoke=$(inheritors ENVOY_SMOKE_IMAGE)
  held_port=$(inheritors ENVOY_SMOKE_HELD_PORT_IMAGE)
  if [ -n "$smoke$held_port" ]; then
    readers=$(printf '%s\n' "$smoke" "$held_port" | sed '/^$/d' | sort -u)
    build_image ENVOY_SMOKE_IMAGE "legion-envoy-smoke:$GITHUB_SHA" "$readers" \
      --nocache_test_results --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE "$SMOKE_IMAGE_TARGET"
  fi
  if [ -n "$held_port" ]; then
    build_image ENVOY_SMOKE_HELD_PORT_IMAGE "legion-envoy-smoke-heldport:$GITHUB_SHA" "$held_port" \
      --test_timeout=900 --test_env=ENVOY_SMOKE_IMAGE --test_env=ENVOY_SMOKE_HELD_PORT_IMAGE \
      "$HELD_PORT_IMAGE_TARGET"
  fi
  # The tests that start a live stack (packages/envoy-client/test/envoy-stack.ts, dispatch-stack.ts,
  # ci-results-stack.ts) and the role takeover smoke start its Go commands from the directory
  # LEGION_ENVOY_STACK_BIN names and build none of them, so no build runs beside their rows that
  # read real clocks.
  local stack
  stack=$(inheritors LEGION_ENVOY_STACK_BIN)
  if [ -n "$stack" ]; then
    build_envoy_stack "$stack"
  fi
  # The targets that read HEAD's whole history through scripts/daemon-contract-order.sh: those
  # that link the daemon API's contract order (x_defs naming STABLE_DAEMON_CONTRACT_ORDER), a test
  # of the part or the inner test a wrapper holds in its data, whose stamp's status command runs
  # it. One fetch serves them all, before any test runs.
  local stamped
  stamped=$(query_part "the part's targets that link the contract order" \
    "attr(x_defs, \"\\bSTABLE_DAEMON_CONTRACT_ORDER\\b\", deps($(part_set), 1))")
  if [ -n "$stamped" ]; then
    fetch_history "$stamped"
    stamp_leg "$stamped"
  fi
  mkdir -p "$legdir"
  # The part's tests that read the worker image's context repositories, and those that build an
  # OCI archive (bazel/oci/defs.bzl tags both): the first decide where the leg's context bytes
  # come from (image_contexts), and the ordinary run writes its execution log for the second,
  # which the evidence step reads.
  query_part "the part's tests tagged image-inputs" "attr(tags, \"\\bimage-inputs\\b\", $(part_set))" > "$legdir/image-inputs"
  query_part "the part's tests tagged oci-archive" "attr(tags, \"\\boci-archive\\b\", $(part_set))" > "$legdir/oci-archive-tests"
  if [ -s "$legdir/image-inputs" ]; then
    image_contexts
  fi
  # The part's Go tests, whose executed results the evidence step converts to test2json events.
  go_tests > "$legdir/go-tests"
  case "$job" in
    test-x86_64 | test-browser) bash "$script_dir/dispatch-e2e-prepare.sh" "$manifest" "$job" "$leg" ;;
  esac
}

# image_contexts: where the context repositories of the worker image come from in a leg whose
# part holds an image-inputs test (the header's prepare). On the full route, every one from its
# upstream URLs, and no remote downloader; on every other route, from upstream each one whose
# repository rule may name other bytes than the cache holds under its sha256 (changed_lock_repos),
# then every blob through the remote cache's downloader.
# why: .github/ci-notes/ci-caches.md#the-remote-downloader
image_contexts() {
  local json route
  json=$(contexts_json)
  route=$(field route)
  if [ "$route" = full ]; then
    context_repos "$json" bases contexts
    upstream_contexts "the full route" "${named_repos[@]}"
    echo "ci-leg: $job leg $leg: the full route writes no remote downloader: the ordinary run reads the repositories it fetched from upstream"
    return 0
  fi
  changed_lock_repos "$json"
  if [ "${#changed_repos[@]}" -gt 0 ]; then
    upstream_contexts "$changed_reason" "${changed_repos[@]}"
  fi
  remote_downloader
}

# contexts_json: builds //packages/daemon:worker_image_contexts_json, the worker image's two
# tables, {"bases": {<FROM reference>: <label>}, "contexts": {<name>: <label>}}, and prints its
# path, read as ci-leg.sh reads a built tool's (browser_identities). A failed build, or a JSON of
# another shape, fails the leg by name.
contexts_json() {
  local target=//packages/daemon:worker_image_contexts_json root files
  bazel build --config=ci "$target" >&2 ||
    fail "building $target failed, so this image leg cannot say which context repositories it reads"
  root=$(bazel info --config=ci execution_root) || fail "reading the execution root for $target failed"
  files=$(bazel cquery --config=ci --output=files "$target") || fail "reading the output of $target failed"
  jq -e '(.bases | type) == "object" and (.contexts | type) == "object" and (.contexts | length) > 0' "$root/$files" > /dev/null 2>&1 ||
    fail "$target wrote $root/$files, which is not {\"bases\": {...}, \"contexts\": {...}} with at least one context, so this image leg cannot say which context repositories it reads"
  printf '%s\n' "$root/$files"
}

# context_repos <json> <table>...: sets named_repos to the repository (@<name>) of each label of
# the tables, in the JSON's order; a label of another shape fails the leg by name. It sets an
# array, not printed lines, so that its failure fails the leg rather than a subshell.
context_repos() {
  local json=$1 table label labels
  shift
  named_repos=()
  for table in "$@"; do
    labels=$(jq -r --arg table "$table" '.[$table][]' "$json") || fail "reading the $table of $json failed"
    while IFS= read -r label; do
      [ -n "$label" ] || continue
      [[ $label =~ ^(@[A-Za-z0-9_.+~-]+)//[^[:space:]]*$ ]] ||
        fail "$json: the $table label \"$label\" names no external repository (@<name>//...)"
      named_repos+=("${BASH_REMATCH[1]}")
    done <<<"$labels"
  done
}

# changed_lock_repos <json>: sets changed_repos to the context repositories this leg fetches from
# upstream before it writes the downloader, and changed_reason to why, and prints each with its
# reason. The downloader serves a blob by its sha256 alone, so it cannot see a lock row whose URL
# moved while its sha256 stayed: each context repository whose lock attribute (read with one
# `bazel mod show_repo`, which fetches nothing) names a file `git diff --quiet "$LEGION_BASE_SHA"
# HEAD --` reports changed (exit 1; 0 is unchanged, and any other exit fails the leg, never a
# skip). Every context and base repository with the no-base fact, which has no base to compare
# with, and when the change edits a .bzl file under bazel/oci/ (inputs.bzl and what it may load:
# a change to the rules' URL logic can change every URL while every lock stays the same).
changed_lock_repos() {
  local json=$1 status
  changed_repos=()
  changed_reason=
  if [ -z "${LEGION_BASE_SHA:-}" ]; then
    context_repos "$json" bases contexts
    changed_repos=("${named_repos[@]}")
    changed_reason="the no-base fact (CI_COMPARISON_KIND=none), which compares no lock"
  else
    status=0
    git diff --quiet "$LEGION_BASE_SHA" HEAD -- 'bazel/oci/*.bzl' || status=$?
    case "$status" in
      0) ;;
      1)
        context_repos "$json" bases contexts
        changed_repos=("${named_repos[@]}")
        changed_reason="the repository rules this change edits: bazel/oci/*.bzl"
        ;;
      *) fail "git diff of bazel/oci/*.bzl against LEGION_BASE_SHA exited $status" ;;
    esac
  fi
  if [ "${#changed_repos[@]}" -gt 0 ]; then
    echo "ci-leg: $job leg $leg: every context and base repository is fetched from upstream, for $changed_reason:"
    printf '  %s\n' "${changed_repos[@]}"
    return 0
  fi
  local repos=() shown repo lock path paths=()
  context_repos "$json" contexts
  repos=("${named_repos[@]}")
  shown=$(bazel mod show_repo "${repos[@]}") || fail "bazel mod show_repo of the context repositories failed, so this image leg cannot read their locks"
  echo "ci-leg: $job leg $leg: the context repositories whose lock this change edits (git diff against LEGION_BASE_SHA $LEGION_BASE_SHA):"
  for repo in "${repos[@]}"; do
    # Bazel prints a section `## <repo>:` for each repository, and a label attribute of the main
    # repository as "//<package>:<name>" (or "@@//...").
    lock=$(awk -v header="## $repo:" '
      /^## / { in_repo = ($0 == header) }
      in_repo && /^  lock = "/ { sub(/^  lock = "/, ""); sub(/",?$/, ""); print }
    ' <<<"$shown")
    [[ $lock =~ ^(@@?)?//([^:]*):([^[:space:]]+)$ ]] ||
      fail "bazel mod show_repo names no lock of the main repository for $repo (\"$lock\"), so this image leg cannot say whether its lock changed"
    path=${BASH_REMATCH[2]:+${BASH_REMATCH[2]}/}${BASH_REMATCH[3]}
    status=0
    git diff --quiet "$LEGION_BASE_SHA" HEAD -- "$path" || status=$?
    case "$status" in
      0) ;;
      1)
        changed_repos+=("$repo")
        paths+=("$path")
        echo "  $repo $path"
        ;;
      *) fail "git diff of $path against LEGION_BASE_SHA exited $status" ;;
    esac
  done
  if [ "${#changed_repos[@]}" -eq 0 ]; then
    echo "  none: no lock of the ${#repos[@]} context repositories changed"
  else
    changed_reason="the context locks this change edits: $(printf '%s\n' "${paths[@]}" | sort -u | paste -sd ' ' -)"
  fi
}

# upstream_contexts <reason> <repo>...: fetches the repositories from their upstream URLs into an
# empty repository cache, with no remote downloader (prepare writes it after this), so each blob
# comes from the URLs its rule names and is held to its sha256 there. A failure fails the leg.
upstream_contexts() {
  local reason=$1 cache repo args=()
  shift
  cache=$(mktemp -d "$RUNNER_TEMP/upstream-repository-cache.XXXX")
  for repo in "$@"; do
    args+=("--repo=$repo")
  done
  bazel fetch --force --repository_cache="$cache" "${args[@]}" ||
    fail "the upstream fetch of $reason failed: $*; a context's URL no longer serves the bytes its lock names (Bazel's error above)"
  echo "ci-leg: $job leg $leg: fetched $# context repositories from their upstream URLs into an empty repository cache, with no remote downloader ($reason)"
}

# remote_downloader: writes runtime.bazelrc.d/remote-downloader.bazelrc, which the service step
# adds to the frozen runtime.bazelrc, so the leg's test runs fetch each context blob through the
# job's remote cache, which serves it by its sha256 from the bucket or fetches it from the URLs
# itself: the cache is the last `common --remote_cache=` of ~/.bazelrc (setup-bazel's
# remote-cache.sh start). Bazel forwards the credentials a rule gives a download (ghcr.io's token
# for a base image's blob) only with propagate_credentials. There is no local fallback: a blob the
# cache cannot serve fails the leg, naming it.
remote_downloader() {
  local cache=
  if [ -f "$HOME/.bazelrc" ]; then
    cache=$(sed -n 's/^common --remote_cache=//p' "$HOME/.bazelrc" | tail -n 1)
  fi
  [ -n "$cache" ] || fail "the image leg reads its contexts through the remote cache's downloader, and ~/.bazelrc names no remote cache"
  mkdir -p "$rc_lines"
  printf '%s\n' "test:ci --experimental_remote_downloader=$cache" \
    "test:ci --experimental_remote_downloader_propagate_credentials=true" > "$rc_lines/remote-downloader.bazelrc"
  echo "ci-leg: $job leg $leg: the leg's test runs fetch each context blob through the remote cache's downloader, $cache ($rc_lines/remote-downloader.bazelrc)"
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

# fetch_history <targets, one a line>: the whole history of HEAD, without its files, for the
# targets that read it through scripts/daemon-contract-order.sh, which refuses a shallow clone and
# reads main's first-parent line from origin/main. The fetch is the one daemon-go's merge-order unit
# ran; HEAD's history holds the change base, and origin/main stays the base validate pointed it at.
# A checkout that is not shallow fetches nothing.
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

# build_envoy_stack materializes the Bazel-built bundle into the leg's stable runtime directory.
# The consuming tests also declare the bundle as data so its bytes participate in their keys.
build_envoy_stack() {
  local readers=$1 dir=$RUNNER_TEMP/envoy-stack-bin named bin
  named=$(paste -sd ' ' - <<<"$readers")
  echo "ci-leg: $job leg $leg: preparing the Bazel-built Envoy stack in $dir for:"
  sed 's/^/  /' <<<"$readers"
  bazel build --config=ci //packages/envoy:envoy_stack_binaries ||
    fail "building //packages/envoy:envoy_stack_binaries failed, so the tests that start them cannot run: $named"
  bin=$(bazel info --config=ci bazel-bin) || fail "reading bazel-bin for //packages/envoy:envoy_stack_binaries failed"
  mkdir -p "$dir"
  cp -a "$bin/packages/envoy/envoy_stack_binaries/." "$dir/" ||
    fail "materializing //packages/envoy:envoy_stack_binaries failed: $named"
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
}

# start_pg_stat: the second Postgres on port 5433, from the pgvector-textsearch row of
# .github/ci-images.yaml with pg_stat_statements preloaded, as the envoy-go job started it; fails
# unless it answers and holds the two settings asked for.
start_pg_stat() {
  docker run -d --name pg-stat-statements -e POSTGRES_PASSWORD=ci -p 5433:5432 ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6 -c shared_preload_libraries=pg_stat_statements,pg_textsearch -c pg_textsearch.compress_segments=off -c max_connections=200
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

# browser_identities: writes runtime.bazelrc's two service identities from `runtime-inputs browser
# <lane>` (the header's service step): the lane pull-request on the pull_request route and full on
# every other. The program reads the checkout from its working directory, which `bazel run` would
# set to its runfiles, so the step builds it and runs it from the checkout's root.
browser_identities() {
  local given
  for given in "${CI_LEG_SERVICES_JSON:-}" "${CI_LEG_SERVICE_IMAGES_JSON:-}" "${CI_LEG_SERVICE_SETTINGS_JSON:-}"; do
    case "$given" in
      '' | null | '{}') ;;
      *) fail "a test-browser leg takes its service identities from runtime-inputs browser, which holds no job service, but the job gives $given" ;;
    esac
  done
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
  local services=${CI_LEG_SERVICES_JSON:-}
  # Every arm64 leg records the same set of services, even if its part does not use pg_stat.
  # This makes an unrelated test's action key independent of which arm64 leg it is packed into.
  if [ "$job" = test-arm64 ] && [ ! -f "$legdir/pg-stat-statements" ]; then
    start_pg_stat
    mkdir -p "$legdir"
    : > "$legdir/pg-stat-statements"
  fi
  if [ -f "$legdir/pg-stat-statements" ]; then
    services=$(jq -c '(if . == null then {} else . end) + {"pg-stat-statements": {id: "pg-stat-statements"}}' <<<"${services:-null}")
  fi
  if [ "$job" = test-browser ] && [ "$playwright" = true ]; then
    browser_identities
  else
    bazel run --config=ci //tools/bazelci/cmd/runtime-inputs -- services \
      --services-json "$services" \
      --images-json "${CI_LEG_SERVICE_IMAGES_JSON:-}" \
      --settings-json "${CI_LEG_SERVICE_SETTINGS_JSON:-}" \
      --bazelrc "$rc"
    [ -s "$rc" ] || fail "runtime-inputs services wrote no $rc"
  fi
  # Runner bytes are keyed by runtime-inputs runner, service bytes/settings by the command above
  # (a Playwright browser leg's by `runtime-inputs browser <lane>`, its container's image and
  # options, prepared contracts, tools and PostgreSQL server, so the cacheable shards key them),
  # and target data, tools, arguments and execution configuration by Bazel itself. Do not hash
  # the caller: an unrelated workflow comment is not a runtime dependency. Uncovered host,
  # Docker/kernel and test-owned service inputs keep their targets external.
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
# ledger, then, for the ordinary run of a leg whose part holds an oci-archive test, Bazel's own
# record of each image archive (oci_archive_evidence); it exits with leg-evidence.sh's status.
cmd_evidence() {
  local status=0
  bash "$script_dir/leg-evidence.sh" "$job" "$leg" "$1" || status=$?
  if [ "$1" = ordinary ] && [ -s "$legdir/oci-archive-tests" ]; then
    oci_archive_evidence
  fi
  exit "$status"
}

# oci_archive_evidence: whether the ordinary run built each image archive or a cache served it,
# read from the run's compact execution log by `bazel-cache spawns`, into
# leg/ordinary/oci-archives.txt and the log, and the runner's disk after the run into
# leg/ordinary/disk.txt. A served test result does not say whether its archive was built, and this
# record does. A reading that fails, as it does over a log with no OciArchive spawn, is UNKNOWN: a
# warning, never a failure of the leg, whose verdict judges its tests.
oci_archive_evidence() {
  local dir=$legdir/ordinary status=0
  mkdir -p "$dir"
  bazel --bazelrc="$rc" run --config=ci //tools/bazelci/cmd/bazel-cache -- spawns --mnemonic OciArchive "$dir" \
    > "$dir/oci-archives.txt" || status=$?
  echo "ci-leg: $job leg $leg: the ordinary run's OciArchive spawns (bazel-cache spawns, $dir/oci-archives.txt):"
  sed 's/^/  /' "$dir/oci-archives.txt"
  if [ "$status" -ne 0 ]; then
    echo "::warning::ci-leg: $job leg $leg: UNKNOWN whether the image archive was built or served: bazel-cache spawns exited $status ($dir/oci-archives.txt)" >&2
  fi
  df -B1 / "$RUNNER_TEMP" > "$dir/disk.txt" ||
    echo "::warning::ci-leg: $job leg $leg: df of / and $RUNNER_TEMP failed, so $dir/disk.txt holds no reading" >&2
}

cmd_ordinary() {
  frozen_rc
  local fresh=()
  case "${CI_LEG_FRESH:-}" in
    true) fresh=(--nocache_test_results) ;;
    '' | false) ;;
    *) fail "CI_LEG_FRESH is $CI_LEG_FRESH; want true, false or empty" ;;
  esac
  # A leg whose part holds an oci-archive test keeps the run's compact execution log, Bazel's own
  # record of each spawn, which the evidence step reads (oci_archive_evidence).
  local log=()
  if [ -s "$legdir/oci-archive-tests" ]; then
    log=(--execution_log_compact_file="$legdir/ordinary/execution-log.binpb.zst")
  fi
  mkdir -p "$legdir/ordinary"
  go_ledger ordinary "$part"
  # A line of the machine as the run starts and every 15 s while it lasts, in this step's own log,
  # which GitHub keeps as the step writes it: when a hosted runner is lost mid-run, no later step of
  # the job runs, and these lines are the only reading of what the runner had left before it went.
  machine_line || true
  # The sleep holds none of the step's output open, so a caller that reads this step's output to
  # its end is not held until the sleep after the kill ends.
  (while sleep "${CI_LEG_MACHINE_SECONDS:-15}" < /dev/null > /dev/null 2>&1; do machine_line || true; done) &
  local watch=$! status=0 started=$SECONDS
  # One command, never restarted: a restart after a lost input truncates the BEP file, so a test
  # that failed before it would leave no trace; build:ci --rewind_lost_inputs recovers the input.
  bazel --bazelrc="$rc" test --config=ci "${fresh[@]}" --experimental_remote_cache_eviction_retries=0 \
    --build_event_json_file="$legdir/ordinary/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs "${log[@]}" --target_pattern_file="$part" || status=$?
  kill "$watch" 2> /dev/null || true
  wait "$watch" 2> /dev/null || true
  printf '%s\n' "$status" > "$legdir/ordinary/status"
  # The verdict step compares uncached attempt work with this wall time.
  printf '%s\n' "$((SECONDS - started))" > "$legdir/ordinary/wall-seconds"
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
  go_ledger fresh "$legdir/daily/set.txt"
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
  echo "ci-leg: $job leg $leg: predicted test work $predicted s; actual executed test work $actual s; ordinary wall $wall s (test work is uncached execution summed across tests)"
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
  bazel --bazelrc="$rc" run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test \
    --requested "$requested" "$bep" > "$verdict" || status=$?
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

cmd_restores() {
  local empty=false infra=false label
  [ "${#labels[@]}" -gt 0 ] || empty=true
  for label in "${labels[@]}"; do
    case "$label" in
      //packages/envoy/infra:* | //packages/envoy/infra/*) infra=true ;;
    esac
  done
  echo "empty=$empty" >> "${GITHUB_OUTPUT:?ci-leg: restores writes its outputs to GITHUB_OUTPUT, which is unset}"
  echo "go-envoy-infra=$infra" >> "$GITHUB_OUTPUT"
  echo "dispatch-build-cache=$dispatch_build_cache" >> "$GITHUB_OUTPUT"
  if [ "$empty" = true ]; then
    echo "ci-leg: $job leg $leg: an empty part, so the leg skips its restores, installs and setup (empty=true)"
  fi
  echo "ci-leg: $job leg $leg: empty=$empty go-envoy-infra=$infra"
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
  *)
    if [ "${#labels[@]}" -eq 0 ]; then
      echo "ci-leg: $job leg $leg: a validated empty part, so $command runs nothing"
      if [ "$command" = ordinary ]; then
        echo "ci-leg: $job leg $leg: predicted test work 0 s; actual executed test work 0 s; ordinary wall 0 s (empty part)"
      fi
      exit 0
    fi
    "cmd_$command"
    ;;
esac
