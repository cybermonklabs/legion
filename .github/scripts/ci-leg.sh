#!/usr/bin/env bash
# ci-leg.sh <subcommand> <job> <leg>: the steps of one leg of a test job of ci.yaml (test-arm64,
# test-x86_64 or test-browser), from the part the targets job chose for it to the leg's verdict.
#
# What it reads: the targets job's artifact ci-targets, which the leg downloads to
# $RUNNER_TEMP/ci-targets before its first call:
#   selection.json         the run's manifest, which targets writes after every check and the
#                          partition: run_id, run_attempt, head_sha, route, complete: true, and
#                          legs.<job>.<leg> for every leg of every test job, each {labels: [...],
#                          bun_checkout, playwright, dispatch_host, machine_watch,
#                          dispatch_build_cache, docker, env_inherit: [...], daily: [...],
#                          daily_withheld: {...}, step_minutes}; env_inherit is every variable a
#                          test of the part, or a rule its data reaches, declares in its
#                          env_inherit, and step_minutes the test step's limit, which the ordinary
#                          run's deadline reads;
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
#   previous-release.txt   the previous release targets resolved from the base, one commit id: the
#                          newest legion-envoy-v* release in the base's history, which the script
#                          exports as LEGION_PREVIOUS_RELEASE_SHA beside LEGION_BASE_SHA, so
#                          //packages/envoy:edited_migrations' release-order check takes it through
#                          env_inherit; with the no-base fact it reads none and unsets the
#                          variable. In Actions the file must be there, since targets always writes
#                          it; outside Actions (the merge bot's runner, a developer) a missing one
#                          leaves the variable unset with one warning, so that target alone fails,
#                          naming the variable, rather than every leg.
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
#             fails a job whose matrix has no row), and its entry says no docker, else empty=false,
#             so an empty leg skips every restore, install and setup step and runs only this
#             script's steps, while an empty part whose entry says docker (targets.py gives the
#             test Docker's canary, a ci-step test in no part, to its class's one empty leg where
#             the class selects nothing else) sets up, runs the canary's step, and is then passed
#             by validate, ordinary and verdict as a validated empty part; host-go=true where the
#             part holds a label and the leg's ordinary run executes more than its fast tests
#             (every route but pull_request), else false, so a pull request's leg restores none of
#             the host Go caches (go-daemon, go-envoy-test, go-envoy-race), whose every reader is
#             external; go-envoy-infra=true where host-go is true and the part
#             holds one of that entry's two host-go readers,
#             //packages/envoy/infra:go_vet_darwin or //packages/envoy/infra/host:host_pulumilive_test,
#             else go-envoy-infra=false, so no other leg downloads the entry (its size since the fill
#             split its builds by runner is unmeasured; it was 1.2 to 1.6 GB before the split);
#             go-envoy-darwin-vet=true where host-go is true and the part holds
#             //packages/envoy:go_vet_darwin, else go-envoy-darwin-vet=false, so only the leg that
#             runs that vet restores its own darwin build cache (about 1 GB, ci.yaml's test-x86_64);
#             dispatch-build-cache, the entry's
#             fact; docker, the entry's fact that the part holds a requires-docker test or that
#             targets.py gave the leg the canary's step, so the leg starts the test Docker and runs
#             its canary first (ci.yaml); and, for each tool an install step of ci.yaml puts at a
#             path its tests read from a variable and puts on no PATH (so the runner's identity,
#             LEGION_RUNNER_TOOLS, is the same with it or without it), <tool>=true where the entry's
#             env_inherit (the variables the part's tests, and the rules their data reaches,
#             declare) holds that variable, else <tool>=false: uv (LEGION_TEST_UV) and
#             docker-plugin (ENVOY_INFRA_DOCKER_PLUGIN), so a leg installs only what its tests read
#             (Claude Code and Codex are declared tools of the tests that run them,
#             bazel/tools/defs.bzl, which no leg installs). A leg number the manifest does not hold
#             fails here, first, as validate says. It runs no Bazel command.
#   validate  Reads selection.json, the part file, base.txt and previous-release.txt and fails,
#             naming the reason, on: no manifest; a manifest that is not one JSON object; complete
#             other than true; a manifest
#             of another run or another head (run_id and head_sha against GITHUB_RUN_ID and
#             GITHUB_SHA), or of a later attempt (run_attempt above GITHUB_RUN_ATTEMPT); no entry
#             for this job and leg, which refuses a leg number the manifest does not hold (targets
#             writes each job's legs 1 to the count its selection needs, and the job's matrix is
#             those numbers), or a malformed one; no part file; an entry whose labels differ
#             from the part file's lines; a daily set holding a label the part does not, or one
#             twice; no base.txt, or one that is neither one 40-hex commit id nor, outside
#             Actions, the no-base fact; with a base, a previous-release.txt that is not one 40-hex
#             commit id, or, in Actions, none. A manifest of an earlier
#             attempt of this run and head is this leg's: a re-run of the run's failed jobs runs the
#             failed legs again and not targets, so they read the ci-targets that targets uploaded
#             on the attempt that ran it. Then, in every leg, it checks that the leg's own
#             checkout holds that base as an ancestor of the commit the leg tests, and the
#             previous release, and points origin/main at the base for the tests that read history
#             (tools/moves/registry's TestRegistryMoves reads origin/main and the merge base): a
#             shallow checkout, a base the checkout does not hold, a base that is no ancestor of
#             HEAD and a previous release the checkout does not hold each fail the leg by name,
#             since the leg's step "Fetch HEAD's and main's history, without their
#             files" put that history there before any of this. An entry with no label is a
#             validated empty part: it writes leg/empty-part, the manifest's SHA-256, and the leg
#             runs no test.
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
#             where a test of the part inherits ENVOY_SMOKE_IMAGE or ENVOY_SMOKE_HELD_PORT_IMAGE (a
#             bazel query of the part's env_inherit), the listener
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
#             tests that inherit it and to no other; in a test-x86_64 leg whose entry's env_inherit
#             holds LEGION_TEST_OMP (Oh My Pi's only Linux build is linux-x64, and no other job
#             installed it before), the Oh My Pi build .omp-pin names,
#             from Bazel's declared repository of it (//bazel/tools:omp, held to the worker image's
#             ARG OMP_SHA256), which reads the archive from the repository cache setup-bazel
#             restored and downloads it only where that cache lacks it, laid out at
#             $RUNNER_TEMP/omp-<the archive's sha256>, so the path names the bytes and is the key of
#             those bytes in each test that inherits it; no other leg lays it out. A failed build
#             fails the leg by name, and so does a repository whose row names no sha256. It is
#             recorded in leg/omp, one `LEGION_TEST_OMP=<binary>` line, which every later
#             subcommand exports as it exports leg/images;
#             and, where a target of the part, or the inner test of a wrapper it holds, links the
#             daemon API's contract order (x_defs naming STABLE_DAEMON_CONTRACT_ORDER, a bazel
#             query), the stamp daemon-go's merge-order unit gave
#             its run: runtime.bazelrc.d/stamp.bazelrc, two lines, `test:ci --stamp=true` and
#             `test:ci --workspace_status_command=bazel/go/contract-order-status.sh`, which the
#             service step adds to runtime.bazelrc, recorded with those targets in leg/stamp;
#             leg/go-tests, the part's Go tests, one label a line (go_tests: each go_test, and
#             each wrapper whose data holds a ci-inner go_test), whose executed results the
#             evidence step converts to test2json events; for a part with a Go test, the Go
#             SDK's test2json that conversion runs, so it runs no go command: built by Bazel as
#             //bazel/go:test2json, copied to $RUNNER_TEMP/test2json and named in leg/test2json
#             (a failed build is a warning that leaves no leg/test2json, and the evidence step
#             then fails by name); and, in a test-x86_64 or test-browser leg,
#             dispatch-e2e-prepare.sh over the leg's entry in the manifest, which makes only the
#             browser preparations its playwright and dispatch_host facts name,
#             never reading a label, and uses the node_modules already there.
#   service   Writes $RUNNER_TEMP/runtime.bazelrc once, after the leg's services started, as
#             `test:ci --test_env=NAME=value` lines (test:ci, since --config=ci expands .bazelrc's
#             test:ci --test_env=NAME after every plain test line): LEGION_SERVICE_IMAGES and
#             LEGION_SERVICE_SETTINGS from `runtime-inputs services` over the job's own container,
#             which every test of test-browser runs in: BROWSER_IMAGE and
#             BROWSER_CONTAINER_OPTIONS, which a test-browser leg fails by name without, while a
#             host leg's are the identities of no service. The job's services (its Postgres, its
#             NATS) are in neither: a test that reads one is external, so it
#             executes whatever its key. In a test-browser leg whose entry says playwright
#             (a Dispatch Playwright target, which starts the service "dispatch-browser" in the
#             browser container), the two identities of `runtime-inputs browser` in their place
#             instead: the bytes those targets run that no target declares (the contracts bundle
#             prepare built, the generated API types and OpenAPI document, the leg's tools, the
#             container's image and options from BROWSER_IMAGE and BROWSER_CONTAINER_OPTIONS, and
#             its PostgreSQL server). A failed run or output other than the two assignments fails
#             the leg by name. In a test-arm64 leg,
#             GOCACHE at the one fixed path the go-daemon restore fills; then every
#             line of $RUNNER_TEMP/runtime.bazelrc.d/*.bazelrc, which a step before this one may
#             write. Each further line must be a `test:ci --<option>=<value>` line; none may name
#             LEGION_RUN_FUZZ_ITERS or LEGION_KEPT_PROPERTY_RUNS, the reduced counts a developer
#             may set by hand, since CI runs every test at its full count, and no --test_env name
#             may be set twice. Then it makes the file read-only and records its SHA-256 in
#             leg/runtime.bazelrc.sha256.
#   ordinary  The ordinary run: `bazel --bazelrc=$RUNNER_TEMP/runtime.bazelrc test --config=ci` over
#             the part, its BEP in leg/ordinary/bep.json, with file:// paths for leg-evidence.sh and
#             unzipped test outputs, and --nocache_test_results where CI_LEG_FRESH is true (a fresh
#             named-job dispatch). A lost remote-cache input is recovered inside that one command
#             (.bazelrc's build:ci --rewind_lost_inputs), and Bazel's restart of the whole command
#             after one is off (--experimental_remote_cache_eviction_retries=0), since each restart
#             truncates the BEP file and would erase a test that failed before it. It reruns an
#             incomplete cached browser PASS only for a target missing an alone project's report
#             or row count, keeping the other targets' evidence under the same deadline. It records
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
#             An entry with no step_minutes of at least 2 fails the step by name. Before Bazel starts, `leg-evidence.sh ledger` writes the run's pre-execution
#             Go ledger, which tools/bazelci/cmd/ci-test-results reads from the run's artifact, under
#             leg/<run>/go-test-events/bazel/: invocations.jsonl, the one line {"name":
#             "<job>-<leg>"}, and in <job>-<leg>/ targets.txt, the labels the run requests, and an
#             empty executed.jsonl, so a missing or cut BEP never reads as a run with nothing in it.
#             Before Bazel starts and after its client ends, it reads the kernel's out-of-memory
#             kill counts (oom_kills: /proc/vmstat's oom_kill and the job cgroup's memory.events
#             oom_kill) into leg/ordinary/oom-kills.json, {"vmstat":{"before":N,"after":N},
#             "cgroup":{...}}, null for a count it cannot read, never 0, and logs both, so
#             failed-targets marks the leg's file when the kernel killed a process during the run.
#             Before the first reading it plants one kill (oom_control: `tail /dev/zero` in a 32 MiB
#             systemd scope). Where it ran, a count it does not raise by 1 reads as unread, since it
#             is blind; where it cannot run (no systemd in a job container), the counts are used as
#             read and oom-kills.json's control says `not_run (exit N)`. It logs which, and whether
#             systemd-oomd or earlyoom runs.
#   evidence  ci-leg.sh evidence <job> <leg> <ordinary|fresh>: leg-evidence.sh beside this file,
#             which keeps the run's results, testlogs, each failed action's stderr and its Go
#             tests' test2json events (each executed result's file listed in the ledger's
#             executed.jsonl), then the rest of the run's Go ledger, where the run has one: a copy
#             of its BEP as bep.json, and go-targets.txt, the labels of leg/go-tests that the BEP
#             configured, executed or reused: each go_test, and each wrapper whose data holds a
#             ci-inner go_test, as a Go service_test does, never a shell service_test. A run that
#             started no bazel test (a validated empty part) has no ledger, and gets none. It
#             validates no manifest, and exits with leg-evidence.sh's status.
#   daily     The daily pair, on a run that owes it (CI_DAILY_PAIR true): the leg's daily set again
#             from nothing, then `bazel-cache daily` over the two BEPs.
#             why: .github/ci-notes/ci-caches.md#the-daily-run-with-no-cache
#   verdict   The leg's verdict. A validated empty part passes when leg/empty-part holds this
#             manifest's SHA-256. Otherwise it runs `bazel-cache verdict --command test --requested
#             <part> --action-logs leg/ordinary/action-stderr` over leg/ordinary/bep.json, which
#             reads each failed build's log line from the stderr the evidence step kept, and reads
#             its JSON, never its exit status alone (it exits 0 for PASS, FAIL and INCOMPLETE): the
#             leg passes only on outcome PASS with complete true overall and for every label of the
#             part, so a FLAKY summary or any failed attempt fails it. A non-empty part whose
#             ordinary run left no BEP fails by name. Where a daily pair is owed, it also judges the
#             run from nothing the same way, and requires leg/fresh/cache-hits.txt empty and the
#             comparator's status 0. The reader is the tree under test's bazel-cache, built under
#             the frozen rc in the leg's own Bazel server. Where that build fails (a member broke a
#             package the reader depends on), the leg builds the reader from the change base through
#             base-tool.sh beside this file and judges with it, so the leg still has a verdict.
#   failed-targets
#             After a failed verdict: leg-failed-targets.sh beside this file. Its queries run under
#             the frozen rc; merge-bot-check failed-targets is built from the change base
#             (base-tool.sh), except in a run outside GitHub Actions with no change base
#             (CI_COMPARISON_KIND=none), which builds it from the checkout.
#
# Every subcommand but evidence validates the manifest first, so each acts on the same validated
# entry, and none acts on a manifest validate refused; on a validated empty part, prepare,
# service, ordinary and daily do nothing. Then each exports the variables leg/images, leg/envoy-stack
# and leg/omp record (export_prepared), which a subcommand before prepare finds none of. Bazel
# records its client's environment in its build events, so the script unsets the token-request
# variables before any Bazel command.
#
# Exit codes: 0 done, 1 a failure (each reason a GitHub error annotation on stderr), 2 a usage
# error.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
usage='usage: ci-leg.sh restores|validate|prepare|service|ordinary|daily|verdict|failed-targets <job> <leg>, or ci-leg.sh evidence <job> <leg> <ordinary|fresh>'
command=${1:-}
case "$command:$#" in
  restores:3 | validate:3 | prepare:3 | service:3 | ordinary:3 | daily:3 | verdict:3 | failed-targets:3 | evidence:4) ;;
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
previous_file=$RUNNER_TEMP/ci-targets/previous-release.txt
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

# previous_release: checks previous-release.txt and exports LEGION_PREVIOUS_RELEASE_SHA from it.
# Outside Actions a missing file leaves the variable unset with a warning, not a failure: only
# //packages/envoy:edited_migrations reads it, and bazel/sh/checkout.sh fails that target naming
# it, so the leg's other tests still run.
previous_release() {
  if [ ! -f "$previous_file" ]; then
    [ "${GITHUB_ACTIONS:-}" != true ] ||
      fail "no previous release: $previous_file is missing (the targets job's artifact ci-targets)"
    unset LEGION_PREVIOUS_RELEASE_SHA
    echo "::warning::ci-leg: $job leg $leg: no previous release: $previous_file is missing, so LEGION_PREVIOUS_RELEASE_SHA is unset and //packages/envoy:edited_migrations fails naming it" >&2
    return 0
  fi
  local previous
  previous=$(< "$previous_file")
  [[ $previous =~ ^[0-9a-f]{40}$ ]] ||
    fail "malformed previous release: $previous_file holds \"$previous\", not one 40-hex commit id"
  export LEGION_PREVIOUS_RELEASE_SHA=$previous
}

# validate_selection: checks the manifest, the part, the base and the previous release (the
# header's validate), sets labels, daily, inherited (the entry's env_inherit), bun_checkout,
# playwright, machine_watch and manifest_sha from them, and exports LEGION_BASE_SHA and
# LEGION_PREVIOUS_RELEASE_SHA.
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
    unset LEGION_BASE_SHA LEGION_PREVIOUS_RELEASE_SHA
    export CI_COMPARISON_KIND=none
  else
    unset CI_COMPARISON_KIND
    export LEGION_BASE_SHA=$base
    previous_release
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
  export LEGION_BROWSER_IDENTITY_FILE="$RUNNER_TEMP/run-identity.env"
  # The external tests that read the job's Postgres inherit this (bazel/go/services.bzl#JOB_URLS).
  # Those tagged no-sandbox write it from outside the sandbox, so their test binaries share one test
  # connection budget for that server rather than one each under their own TMPDIR; a sandboxed one
  # could not, since the sandbox mounts the runner's home, which holds $RUNNER_TEMP, read-only.
  if [ -n "${DISPATCH_TEST_DATABASE_URL:-}" ]; then
    export DISPATCH_TEST_SLOTS_DIR="$RUNNER_TEMP/dispatch-test-slots"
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

# point_origin_main: the checkout holds the change base base.txt names, as an ancestor of the
# commit this leg tests, and the previous release previous-release.txt names, and origin/main names
# the base. The leg's step "Fetch HEAD's and main's history, without their files" put HEAD's and
# main's whole history and the release tags in the checkout, so this reads git and fetches
# nothing: a shallow checkout, a base the checkout does not hold, a base that is no ancestor of
# HEAD and a previous release the checkout does not hold each fail the leg by name rather than
# being fetched past, since each of them means this leg tests another history than the one targets
# measured. The reads run with GIT_NO_LAZY_FETCH=1: the history step makes the checkout a partial
# clone of origin, where git would otherwise fetch a commit it lacks the moment a read names it. A
# run with no base leaves origin/main as it is.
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
  if [ -n "${LEGION_PREVIOUS_RELEASE_SHA:-}" ]; then
    GIT_NO_LAZY_FETCH=1 git cat-file -e "$LEGION_PREVIOUS_RELEASE_SHA^{commit}" 2> /dev/null ||
      fail "the checkout holds no commit $LEGION_PREVIOUS_RELEASE_SHA, the previous release $previous_file names"
  fi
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
  # env_inherit, not an attr query of the part: a timed service test inherits its service's
  # variables. Oh My Pi's only Linux build is linux-x64.
  if [ "$job" = test-x86_64 ] && inherits LEGION_TEST_OMP; then
    prepare_omp
  fi
  # The targets whose stamp's status command runs scripts/daemon-contract-order.sh, which refuses
  # a shallow clone and reads main's first-parent line from origin/main: those that link the
  # daemon API's contract order (x_defs naming STABLE_DAEMON_CONTRACT_ORDER), a test of the part
  # or the inner test a wrapper holds in its data.
  local stamped
  stamped=$(query_part "the part's targets that link the contract order" \
    "attr(x_defs, \"\\bSTABLE_DAEMON_CONTRACT_ORDER\\b\", deps($(part_set), 1))")
  if [ -n "$stamped" ]; then
    stamp_leg "$stamped"
  fi
  # The part's Go tests, whose executed results the evidence step converts to test2json events,
  # with the Go SDK's test2json this step builds for it.
  mkdir -p "$legdir"
  go_tests > "$legdir/go-tests"
  if [ -s "$legdir/go-tests" ]; then
    prepare_test2json
  fi
  case "$job" in
    test-x86_64 | test-browser) bash "$script_dir/dispatch-e2e-prepare.sh" "$manifest" "$job" "$leg" ;;
  esac
}

# prepare_test2json: the Go SDK's test2json, //bazel/go:test2json (bazel/go/sdk_command.bzl), which
# the remote cache serves, copied out of Bazel's output tree to $RUNNER_TEMP/test2json, and that
# path recorded in leg/test2json, from which leg-evidence.sh runs it. The runner's
# `go tool test2json` would build it into the job's Go build cache first: the SDK ships none. The
# binary is bazel-bin/bazel/go/test2json, the file the rule declares under its own name; no cquery
# reads it, since cquery takes test:ci's options and its run would discard the build's analysis.
# A failure here is a warning and leaves no leg/test2json: the tests still run, and the evidence
# step fails, naming leg/test2json, once it has a Go result to convert, as a failed conversion
# failed it before. The copy replaces an earlier one (Bazel leaves its outputs read-only), so a
# second prepare in one RUNNER_TEMP passes.
prepare_test2json() {
  local bin why=
  rm -f -- "$legdir/test2json"
  if ! bazel build --config=ci //bazel/go:test2json; then
    why="building //bazel/go:test2json failed"
  elif ! bin=$(bazel info --config=ci bazel-bin); then
    why="reading bazel-bin for //bazel/go:test2json failed"
  elif [ ! -x "$bin/bazel/go/test2json" ]; then
    why="//bazel/go:test2json built no executable $bin/bazel/go/test2json"
  elif ! cp -f -- "$bin/bazel/go/test2json" "$RUNNER_TEMP/test2json"; then
    why="copying //bazel/go:test2json to $RUNNER_TEMP/test2json failed"
  fi
  if [ -n "$why" ]; then
    echo "::warning::ci-leg: $job leg $leg: $why, so the evidence step fails when it has a Go result to convert" >&2
    return 0
  fi
  printf '%s\n' "$RUNNER_TEMP/test2json" > "$legdir/test2json"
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
  printf '%s\n' "let p = $(part_set) in kind(\"(go|sh|service|timed_service)_test rule\", \$p) + attr(tags, \"\\bci-inner\\b\", kind(\"^go_test(_binary)? rule\$\", labels(data, \$p)))" > "$file"
  rules=$(bazel query --query_file="$file" --output=streamed_jsonproto --noproto:rule_inputs_and_outputs \
    --noproto:locations --proto:output_rule_attrs=data,tags) || fail "the query of the part's Go tests failed"
  jq -rn '
    def listed($name): [.attribute[]? | select(.name == $name) | .stringListValue[]?];
    def inner: listed("tags") | any(.[]; . == "ci-inner");
    [inputs | select(.type == "RULE") | .rule] as $rules
  | [$rules[] | select((.ruleClass == "go_test" or .ruleClass == "go_test_binary") and inner) | .name] as $inners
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

# export_prepared: exports each variable leg/images, leg/envoy-stack and leg/omp record, so this
# subcommand's Bazel commands pass what prepare readied, an image's tag, the Envoy stack's directory
# or Oh My Pi's path, to the tests that inherit its variable.
export_prepared() {
  local record assignment
  for record in "$legdir/images" "$legdir/envoy-stack" "$legdir/omp"; do
    [ -f "$record" ] || continue
    while read -r assignment _; do
      export "${assignment?}"
    done < "$record"
  done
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
    bash "$script_dir/dispatch-browser-runtime-inputs.sh" --bazelrc "$rc" ||
      fail "the browser shards' runtime inputs are unknown (the error above names the cause)"
    echo "ci-leg: $job leg $leg: the browser runtime inputs are this leg's service identities"
  else
    bazel run --config=ci //tools/bazelci/cmd/runtime-inputs -- services \
      --images-json "$images" --settings-json "$settings" --bazelrc "$rc"
    [ -s "$rc" ] || fail "runtime-inputs services wrote no $rc"
  fi
  # Runner bytes are keyed by runtime-inputs runner, the container by the command above (a
  # Playwright browser leg's by `runtime-inputs browser`, its container's image and
  # options, prepared contracts, tools and PostgreSQL server, so the cacheable shards key them), a
  # tool a test finds through a LEGION_TEST_* path by that path (its install names the pinned
  # bytes, and only the targets that read it inherit it), and target data, declared tools,
  # arguments and execution configuration by Bazel itself. Do not hash the caller: an unrelated
  # workflow comment is not a runtime dependency. Uncovered host, Docker/kernel and job-service
  # inputs keep their targets external.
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

# oom_kills <vmstat|cgroup>: the kernel's count of processes its out-of-memory killer ended: the
# whole machine's oom_kill of /proc/vmstat (Linux 4.13 and later), which on a hosted runner, one job
# a machine, also counts the requires-docker containers outside the job's cgroup, or the oom_kill
# of the job cgroup's memory.events (cgroup v2, the 0:: line of /proc/self/cgroup), which counts
# every process under it. null where it cannot be read: no file, or no oom_kill line in it, as on a
# kernel that keeps none. CI_LEG_VMSTAT and CI_LEG_MEMORY_EVENTS name other files for the test.
oom_kills() {
  local file count='' cgroup=''
  case "$1" in
    vmstat) file=${CI_LEG_VMSTAT:-/proc/vmstat} ;;
    cgroup)
      file=${CI_LEG_MEMORY_EVENTS:-}
      if [ -z "$file" ]; then
        cgroup=$(awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup 2> /dev/null) || cgroup=''
        file=/sys/fs/cgroup$cgroup/memory.events
      fi
      ;;
  esac
  count=$(awk '$1 == "oom_kill" { print $2; exit }' "$file" 2> /dev/null) || count=''
  if [[ $count =~ ^[0-9]+$ ]]; then printf '%s' "$count"; else printf null; fi
}

# oom_span <before> <after>: a count's two readings for the log, "unreadable" where either is null.
oom_span() {
  if [ "$1" = null ] || [ "$2" = null ]; then printf unreadable; else printf '%s to %s' "$1" "$2"; fi
}

# oom_control: the planted kill that shows each count can see one. It runs `tail /dev/zero`, whose
# memory grows without end, in a transient systemd scope held to 32 MiB with no swap, so the
# kernel's out-of-memory killer ends it there within about a second; it never runs past 30 s. It
# prints `ran` where the killer ended it, whose SIGKILL reaches this shell as exit 137 through sudo
# and timeout, else `not_run (exit N)`, as in a job container that has no systemd (test-browser).
# CI_LEG_OOM_CONTROL names another command for the test, whose exit is read the same way.
oom_control() {
  local status=0
  if [ -n "${CI_LEG_OOM_CONTROL:-}" ]; then
    bash -c "$CI_LEG_OOM_CONTROL" > /dev/null 2>&1 || status=$?
  else
    timeout 30 sudo -n systemd-run --scope --quiet -p MemoryMax=32M -p MemorySwapMax=0 -- tail /dev/zero \
      > /dev/null 2>&1 || status=$?
  fi
  if [ "$status" -eq 137 ]; then printf ran; else printf 'not_run (exit %s)' "$status"; fi
}

# oom_controlled <control> <before> <after>: after, where the planted kill ran and raised the count
# from before by exactly 1, else null: a count that did not see the kill it was shown is blind, so
# it reads as unread, never as 0. Where the kill did not run, the count is used as read, unproven,
# and the leg's oom-kills.json says so in control.
oom_controlled() {
  if [ "$1" != ran ]; then
    printf '%s' "$3"
  elif [ "$2" != null ] && [ "$3" != null ] && [ "$3" -eq $(($2 + 1)) ]; then
    printf '%s' "$3"
  else
    printf null
  fi
}

# oom_killers: whether systemd-oomd and earlyoom run, out-of-memory killers in userspace whose kills
# raise neither count; "unknown" where systemctl cannot say, as in a job container.
oom_killers() {
  local state oomd earlyoom
  state=$(systemctl is-active systemd-oomd 2> /dev/null) || true
  oomd=${state:-unknown}
  state=$(systemctl is-active earlyoom 2> /dev/null) || true
  earlyoom=${state:-unknown}
  printf 'systemd-oomd %s, earlyoom %s' "$oomd" "$earlyoom"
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
    [ -z "$pid" ] || kill -INT "$pid" 2> /dev/null || true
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

# A wait a trap interrupts returns 128 and the signal's number; wait again while the client runs,
# then once more for the client's own exit, which bash keeps for a reaped child.
await_ordinary_client() {
  local last
  while :; do
    status=0
    wait "$pid" || status=$?
    kill -0 "$pid" 2> /dev/null || break
  done
  last=0
  wait "$pid" || last=$?
  status=$last
  pid=''
}

# Use the same project and test.log path as the browser row reader and evidence collector.
missing_browser_cache_outputs() {
  local bep=$1 expected=$RUNNER_TEMP/ci-targets/browser-expected.json rows label project uri outputs
  [ -f "$expected" ] && [ -f "$bep" ] || return 0
  rows=$(jq -Rrn --slurpfile expected "$expected" --rawfile part "$part" '
    def canonical: sub("^@@?(?=//)"; "");
    ($part | split("\n")) as $requested
    | ($expected[0].targets | map(select(.project != null and (.label | endswith("_alone")))
      | {key: (.label | canonical), value: .project}
      | select(.key as $label | $requested | index($label))) | from_entries) as $alone
    | [inputs | fromjson? |
        ((.id.testResult // .id.testSummary).label // "" | canonical) as $label
        | select($alone[$label] != null) | {label: $label, result: .testResult, summary: .testSummary}]
    | group_by(.label)[]
    | (map(.result // empty)) as $results
    | select((map(.summary.overallStatus // empty)) == ["PASSED"])
    | select(($results | length) > 0 and all($results[]; .status == "PASSED" and
        (.cachedLocally == true or .executionInfo.cachedRemotely == true)))
    | .[0].label as $label
    | [$label, $alone[$label], (first($results[].testActionOutput[]? | select(.name == "test.log") | .uri) // "")]
    | @tsv
  ' "$bep") || return
  while IFS=$'\t' read -r label project uri; do
    [ -n "$label" ] || continue
    case "$uri" in
      file://*/testlogs/*/test.log)
        outputs=${uri#file://}
        outputs=${outputs%/test.log}/test.outputs
        if [ -f "$outputs/blob-report/report-alone-$project.zip" ] && [ -f "$outputs/rows/alone-$project.txt" ]; then
          continue
        fi
        ;;
    esac
    printf '%s\n' "$label"
  done <<< "$rows"
}

# A retry that did not finish cannot borrow the first invocation's completion marker.
merge_browser_retry() {
  local first=$1 retry=$2 targets=$3
  [ -f "$retry" ] || : > "$retry"
  jq -Rrn --rawfile retry "$retry" --rawfile targets "$targets" '
    def event_label: (.id | .targetConfigured // .targetCompleted // .targetSummary //
      .testResult // .testSummary // .testProgress).label // "" | sub("^@@?(?=//)"; "");
    def infrastructure_exit: . != 0 and . != 1 and . != 3;
    ($targets | split("\n") | map(select(length > 0))) as $wanted
    | ($retry | split("\n") | map(select(length > 0) | try fromjson catch null)) as $events
    | ([ $events[] | select(.id.buildFinished != null) ][0]) as $finished
    | ($events[-1].lastMessage == true and $finished.finished.exitCode != null and all($events[]; . != null)) as $ended
    # Numeric file-set IDs from the two invocations can collide.
    | inputs as $line
    | ($line | try fromjson catch null) as $event
    | if $event.id.buildFinished != null then
        ($events[] | select(.id.actionCompleted != null or (event_label as $label | $wanted | index($label))) |
          del(.completed.outputGroup) | tojson),
        (($event.finished.exitCode.code // 0) as $first_exit
         | ($finished.finished.exitCode.code // 0) as $retry_exit
         | if ($first_exit | infrastructure_exit | not)
             and (($retry_exit | infrastructure_exit) or $first_exit == 0)
             and $finished.finished.exitCode != null
           then ($event | .finished = $finished.finished | tojson) else $line end)
      elif ($event | event_label) as $label | $wanted | index($label) then empty
      elif $event.lastMessage == true and ($ended | not) then $event | del(.lastMessage) | tojson
      else $line end
  ' "$first"
}

cmd_ordinary() {
  frozen_rc
  local fresh=()
  case "${CI_LEG_FRESH:-}" in
    true) fresh=(--nocache_test_results) ;;
    '' | false) ;;
    *) fail "CI_LEG_FRESH is $CI_LEG_FRESH; want true, false or empty" ;;
  esac
  # A pull request's legs run the reached fast tests alone: targets.py's pull_request route leaves
  # out each test whose timeout is long or eternal and each external one, and these filters hold
  # Bazel to the same rule, so the merge group or the train runs those once.
  # why: .github/ci-notes/ci-job-targets.md#the-pull-request-selection
  local fast=()
  if fast_only; then
    fast=(--test_timeout_filters=short,moderate --test_tag_filters=-external)
  fi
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
  # A line of the machine as the run starts and every 15 s while it lasts, in this step's own log,
  # which GitHub keeps as the step writes it: when a hosted runner is lost mid-run, no later step of
  # the job runs, and these lines are the only reading of what the runner had left before it went.
  machine_line || true
  # The kernel's out-of-memory kill counts as the run starts, each first shown a planted kill: where
  # the kill ran, a count it does not raise by 1 reads as unread; where it could not run, the counts
  # are used as read, unproven, and oom-kills.json says so. Read again when the run ends, a rise
  # says the kernel killed a process meanwhile, perhaps the compiler rules_go's builder runs, after
  # which the builder exits 1 as for a compile error; failed-targets marks the leg's file for it.
  local control control_vmstat control_cgroup vmstat_shown cgroup_shown vmstat_before cgroup_before
  control_vmstat=$(oom_kills vmstat)
  control_cgroup=$(oom_kills cgroup)
  control=$(oom_control)
  vmstat_shown=$(oom_kills vmstat)
  cgroup_shown=$(oom_kills cgroup)
  vmstat_before=$(oom_controlled "$control" "$control_vmstat" "$vmstat_shown")
  cgroup_before=$(oom_controlled "$control" "$control_cgroup" "$cgroup_shown")
  if [ "$control" = ran ]; then
    echo "ci-leg: $job leg $leg: a planted out-of-memory kill moved the counts: machine $(oom_span "$control_vmstat" "$vmstat_shown"), job cgroup $(oom_span "$control_cgroup" "$cgroup_shown"); a count it did not raise by 1 reads as unread; userspace killers: $(oom_killers)"
  else
    echo "ci-leg: $job leg $leg: the planted out-of-memory kill did not run ${control#not_run }, so the counts are used as read, unproven; userspace killers: $(oom_killers)"
  fi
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
  local watch=$! status=0 started=$SECONDS pid signals=0 cut='' timer
  # One command, never restarted: a restart after a lost input truncates the BEP file, so a test
  # that failed before it would leave no trace; build:ci --rewind_lost_inputs recovers the input.
  # A subshell's exec starts the client with this shell's own dispositions, where a background
  # simple command would start it with SIGINT ignored.
  (exec bazel --bazelrc="$rc" test --config=ci "${fresh[@]}" "${fast[@]}" --experimental_remote_cache_eviction_retries=0 \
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
  await_ordinary_client
  local first_status=$status recovery_error='' needed='' first=$legdir/ordinary/bep.json
  if [ "$job" = test-browser ] && [ "${#fresh[@]}" -eq 0 ] && [ -z "$cut" ] &&
    [ "$status" -ne 8 ] && [ "$status" -ne 130 ] && [ "$status" -ne 143 ]; then
    needed=$(missing_browser_cache_outputs "$first") || recovery_error='could not read cached browser results'
  fi
  if [ -n "$needed" ] && [ -z "$recovery_error$cut" ]; then
    local retry_dir=$legdir/ordinary/cache-recovery retry_part retry_bep
    retry_part=$retry_dir/targets.txt retry_bep=$retry_dir/rerun.json
    mkdir -p "$retry_dir"
    printf '%s\n' "$needed" > "$retry_part"
    if ! cp -- "$first" "$retry_dir/first.json" ||
      ! bash "$script_dir/leg-evidence.sh" snapshot "$job" "$leg" "$retry_part"; then
      recovery_error='could not keep browser evidence before the uncached rerun'
    elif [ -z "$cut" ]; then
      echo "ci-leg: $job leg $leg: rerunning incomplete cached PASS: $(paste -sd ' ' "$retry_part")"
      (exec bazel --bazelrc="$rc" test --config=ci --nocache_test_results "${fast[@]}" --experimental_remote_cache_eviction_retries=0 \
        --build_event_json_file="$retry_bep" --nobuild_event_json_file_path_conversion \
        --nozip_undeclared_test_outputs --target_pattern_file="$retry_part") &
      pid=$!
      [ -z "$cut" ] || kill -INT "$pid" 2> /dev/null || true
      await_ordinary_client
      echo "ci-leg: $job leg $leg: the uncached rerun exited $status"
      if ! merge_browser_retry "$first" "$retry_bep" "$retry_part" > "$retry_dir/merged.json" ||
        ! mv -- "$retry_dir/merged.json" "$first"; then
        recovery_error='could not merge the uncached browser results'
      fi
    fi
  fi
  case "$first_status" in
    0) ;;
    1 | 3)
      case "$status" in 0 | 1 | 3) status=$first_status ;; esac
      ;;
    *) status=$first_status ;;
  esac
  # The client has ended, so a SIGUSR1 still on its way is no cut: the trap goes first, then the
  # timer and the watch are ended and reaped. A kill of this shell ends them with it.
  trap '' USR1
  kill "$timer" "$watch" 2> /dev/null || true
  wait "$timer" 2> /dev/null || true
  wait "$watch" 2> /dev/null || true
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
  local vmstat_after cgroup_after
  vmstat_after=$(oom_kills vmstat)
  cgroup_after=$(oom_kills cgroup)
  printf '{"vmstat":{"before":%s,"after":%s},"cgroup":{"before":%s,"after":%s},"control":"%s"}\n' \
    "$vmstat_before" "$vmstat_after" "$cgroup_before" "$cgroup_after" "$control" > "$legdir/ordinary/oom-kills.json"
  echo "ci-leg: $job leg $leg: the out-of-memory killer's count while Bazel ran: machine $(oom_span "$vmstat_before" "$vmstat_after"), job cgroup $(oom_span "$cgroup_before" "$cgroup_after")"
  # The verdict step compares uncached attempt work with this wall time.
  printf '%s\n' "$((SECONDS - started))" > "$legdir/ordinary/wall-seconds"
  [ -n "$cut" ] || [ "$status" -eq 0 ] || end_left_server "$status"
  echo "ci-leg: $job leg $leg: the ordinary run exited $status; the verdict step judges its BEP"
  [ -z "$recovery_error" ] || fail "$recovery_error"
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
  echo "ci-leg: $job leg $leg: predicted test work $predicted s; actual executed test work $actual s; ordinary wall $wall s (test work is uncached execution summed across tests)"
}

# judge <run> <requested labels file>: reads bazel-cache verdict's judgment of leg/<run>/bep.json
# over the labels, kept as leg/<run>/verdict.json, and names each reason it is not a pass. Each
# failed build's log line comes from leg/<run>/action-stderr, where leg-evidence.sh kept each
# failed action's stderr before a later Bazel command of the output base emptied it. The reader is
# built from the tree under test in the leg's own server, which costs that server one warm build.
# Where a member broke a package the reader depends on, that build fails, and the leg would have no
# verdict and no failed-target file. Then, on that path alone, the reader is built from the change
# base in a worktree of its own (base-tool.sh), which costs a second, cold Bazel server.
judge() {
  local run=$1 requested=$2
  local bep=$legdir/$run/bep.json verdict=$legdir/$run/verdict.json
  if [ ! -f "$bep" ]; then
    problem "a non-empty part whose $run run left no BEP: $bep is missing"
    if [ "$run" = ordinary ]; then report_ordinary_work unknown; fi
    return 0
  fi
  local status=0 reader=(bazel --bazelrc="$rc" --noblock_for_lock run --config=ci //tools/bazelci/cmd/bazel-cache --)
  bazel --bazelrc="$rc" --noblock_for_lock build --config=ci //tools/bazelci/cmd/bazel-cache >&2 || status=$?
  if [ "$status" -ne 0 ] && [ "$status" -ne 9 ]; then
    echo "ci-leg: $job leg $leg: the verdict reader does not build from the tree under test, so it is built from the change base ${LEGION_BASE_SHA:-(none: CI_COMPARISON_KIND=${CI_COMPARISON_KIND:-unset})}"
    reader=(bash "$script_dir/base-tool.sh" "$rc" //tools/bazelci/cmd/bazel-cache)
    status=0
  fi
  if [ "$status" -eq 0 ]; then
    "${reader[@]}" verdict --command test \
      --requested "$requested" --action-logs "$legdir/$run/action-stderr" "$bep" > "$verdict" || status=$?
  fi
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
# fast_only: whether the leg's ordinary run executes its part's fast tests alone, none tagged
# external and none whose timeout is long or eternal (cmd_ordinary's filters), as on the
# pull_request route.
fast_only() {
  [ "$(field route)" = pull_request ]
}

# What CI restores or installs at a path a test reads from a variable rather than from PATH.
# <restores output>=<the variable its tests declare in env_inherit>.
VARIABLE_RESTORES=(uv=LEGION_TEST_UV docker-plugin=ENVOY_INFRA_DOCKER_PLUGIN)

cmd_restores() {
  local empty=false whole=false infra=false darwin_vet=false label pair output variable wanted name restores=()
  # A part with no label skips the leg's setup, unless its entry says docker: then the leg sets up
  # to run the test Docker's canary, its one step of a test, and its empty part runs no test.
  [ "${#labels[@]}" -gt 0 ] || [ "$docker" = true ] || empty=true
  # A leg that runs its fast tests alone (fast_only) restores no host Go cache. Every test that runs
  # the job's host go over its module cache is external: it runs in the checkout (no-sandbox, not
  # cacheable) or fetches modules (requires-network).
  # why: .github/ci-notes/ci-caches.md#which-legs-restore-the-host-go-caches
  if [ "${#labels[@]}" -gt 0 ] && ! fast_only; then
    whole=true
  fi
  for label in "${labels[@]}"; do
    case "$label" in
      //packages/envoy/infra:go_vet_darwin | //packages/envoy/infra/host:host_pulumilive_test) infra=$whole ;;
      //packages/envoy:go_vet_darwin) darwin_vet=$whole ;;
    esac
  done
  echo "empty=$empty" >> "${GITHUB_OUTPUT:?ci-leg: restores writes its outputs to GITHUB_OUTPUT, which is unset}"
  echo "host-go=$whole" >> "$GITHUB_OUTPUT"
  echo "go-envoy-infra=$infra" >> "$GITHUB_OUTPUT"
  echo "go-envoy-darwin-vet=$darwin_vet" >> "$GITHUB_OUTPUT"
  echo "dispatch-build-cache=$dispatch_build_cache" >> "$GITHUB_OUTPUT"
  for pair in "${VARIABLE_RESTORES[@]}"; do
    output=${pair%%=*} variable=${pair#*=} wanted=false
    for name in "${inherited[@]}"; do
      [ "$name" != "$variable" ] || wanted=true
    done
    echo "$output=$wanted" >> "$GITHUB_OUTPUT"
    restores+=("$output=$wanted")
  done
  echo "docker=$docker" >> "$GITHUB_OUTPUT"
  if [ "$empty" = true ]; then
    echo "ci-leg: $job leg $leg: an empty part, so the leg skips its restores, installs and setup (empty=true)"
  elif [ "${#labels[@]}" -eq 0 ]; then
    echo "ci-leg: $job leg $leg: an empty part whose entry says docker, so the leg sets up and runs the test Docker's canary (empty=false)"
  fi
  echo "ci-leg: $job leg $leg: empty=$empty host-go=$whole go-envoy-infra=$infra go-envoy-darwin-vet=$darwin_vet docker=$docker ${restores[*]}"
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
        echo "ci-leg: $job leg $leg: predicted test work 0 s; actual executed test work 0 s; ordinary wall 0 s (empty part)"
      fi
      exit 0
    fi
    "cmd_$command"
    ;;
esac
