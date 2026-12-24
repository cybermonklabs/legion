#!/usr/bin/env bash
# Tests for .github/scripts/ci-leg.sh, the steps of one leg of a test job of ci.yaml:
#   - restores, the leg's first step: empty=true for an empty part, which ci.yaml's restore,
#     install and setup steps skip on, and empty=false otherwise, an empty part whose entry says
#     docker among them (it sets up for the test Docker's canary, then its own steps pass it as a
#     validated empty part); host-go true for a part with a label on every route but
#     pull_request, and false there, for an empty part and for the canary's empty part, with
#     broken copies that read no route or never set them; go-envoy-infra and go-envoy-darwin-vet true only where
#     host-go is and the part holds their readers; uv and docker-plugin true only where the
#     entry's env_inherit holds that tool's variable whole, and no output for Claude Code or
#     Codex, which no leg installs; the leg numbers the manifest gives accepted and one it does
#     not hold refused by name;
#   - the registry range: a merge group's, a dispatch of main's and the merge bot's group route on
#     its two refs is the merged range, and every other run's the head;
#   - a valid empty part passes and runs no Bazel command, and an empty part whose validation left
#     no record fails, so a validated empty part is told apart from missing selection evidence;
#   - a missing, malformed or incomplete manifest, a manifest of another run or another head, or
#     of a later attempt, or with no attempt number, one with no entry for the leg or a malformed
#     one, an entry that differs from the part file, a missing part file, a daily set outside the
#     part, a missing or malformed change base, the no-base fact CI_COMPARISON_KIND=none in a run of
#     Actions, a malformed previous release, a missing one in a run of Actions, and a non-empty part
#     whose ordinary run left no BEP each fail, naming the reason;
#   - the no-base fact outside Actions: exported to Bazel in place of LEGION_BASE_SHA, which it
#     unsets with LEGION_PREVIOUS_RELEASE_SHA, with origin/main left as it is; and with a base, no
#     CI_COMPARISON_KIND reaches Bazel;
#   - the previous release: previous-release.txt's commit reaches Bazel as
#     LEGION_PREVIOUS_RELEASE_SHA, in place of the caller's; outside Actions a missing file sends
#     none, though the caller's environment had one, with one warning;
#   - a failed-only re-run: a leg of attempt 2 takes the selection targets wrote on attempt 1 of
#     the same run and head, runs its part and passes, and an empty part of attempt 1's selection
#     passes as a validated empty part;
#   - the service step's runtime.bazelrc: its lines, its further lines and their refusals, its
#     freeze and its recorded SHA-256; in a test-browser leg whose entry says playwright, the two
#     identities of `runtime-inputs browser`, built and run from the checkout's root with the
#     container's image and options, and refused with no output, one assignment or a failed run;
#     a non-browser leg identifies no service, and a browser leg with no Playwright target
#     identifies its container's image and options, and fails without BROWSER_IMAGE;
#   - the ordinary run's command line, the fuzz and property variables, the change base
#     (LEGION_BASE_SHA) and the event reaching Bazel's client environment, a failed run recorded
#     while the step succeeds, and a fresh dispatch; on the pull_request route the fast filters
#     (short and moderate timeouts, no external test), on group and full neither, with a broken
#     copy that keys them on another route;
#   - the ordinary step run from ci.yaml's own `run:` text as the runner runs it: a plain run ends
#     with Bazel, unsignalled, and leaves no process; the runner's SIGINT and SIGTERM at the step's
#     limit reach the Bazel client as two SIGINTs; the leg's own deadline cuts the client with no
#     signal from outside, as a step in a job container needs, which its wall time shows it did
#     at its deadline and no sooner; the deadline then the runner's two signals forward two and no
#     third; each cut writes its status, fails the step and leaves no
#     process; an entry with no test step limit fails by name; and broken copies (no deadline
#     timer, a timer that fires at a tenth of its time, no exec, a foreground client with no
#     forward, a bare wait under set -e) each fail;
#   - the run's Go ledger, which tools/bazelci/cmd/ci-test-results reads: invocations.jsonl, targets.txt and an empty
#     executed.jsonl before Bazel starts, then bep.json and go-targets.txt, which lists a go_test
#     and a Go service_test and never a shell service_test; none for a leg that runs no bazel test,
#     only the pre-execution part for a run that left no BEP, and the fresh run's own;
#   - the leg verdict reads the reader's judgment, not its exit status: the FLAKY control, Bazel's
#     captured flaky shape (attempt 1 FAILED, attempt 2 PASSED, overallStatus FLAKY, Bazel's exit
#     SUCCESS), fails it; a server that a client which lost it (exit 37) left holding the lock is
#     ended by the ordinary step, with its process group when it leads one as Bazel's server does,
#     so the verdict judges the BEP on a new server, and a server whose lock is free is left
#     running; and the verdict's and the comparator's reads tell Bazel not to
#     wait for a held lock, so a lock still held at the verdict fails it by name, and in neither
#     case does any Bazel call wait for the lock (the stand-in logs each call that waits);
#   - validate's change base in the checkout, read and never fetched: origin/main pointed at
#     base.txt's commit once git finds it under HEAD, and previous-release.txt's commit in the
#     checkout, in a checkout that is not shallow, and a shallow checkout, a base the checkout does
#     not hold, a base that is no ancestor of HEAD, a git that cannot answer and a previous release
#     the checkout does not hold refused by name; and, with the real git in a checkout the real
#     history step made, a merge group whose group ahead merged after targets ran (run
#     49732616412) holding targets' base rather than main's tip, a base off HEAD's history
#     refused, a previous release off it refused with nothing fetched, and a checkout the history
#     step never ran in refused with nothing fetched;
#   - prepare's publication of @bun_checkout; its list of the part's Go tests, a go_test and a
#     wrapper whose data holds a ci-inner go_test, never a shell harness or the inner, and for a
#     part that holds one the Go SDK's test2json, built by Bazel, copied and recorded in
#     leg/test2json, with no go run, a second prepare replacing the read-only copy, and a failed
#     build a warning that leaves no record and prepare passing; for a part with none no
#     test2json built;
#     the listener image, built in the leg (uncached) only for its inheritors and the held-port
#     image's, before the held-port image built on it, each built once (the ordinary run builds
#     neither again) and read back by its ID and its linux/amd64 platform; a part with no
#     inheritor, in an x86_64 leg or a browser leg, builds neither; a failed build of either, a
#     build that leaves no image of its tag, an image of another platform, and a part that holds
#     an image target itself fail by name; each variable reaches the ordinary run; natsd,
#     fixturebuckets and the listener, built through Bazel where a test inherits
#     LEGION_ENVOY_STACK_BIN, and exported to the ordinary run; Oh My Pi, laid out from Bazel's
#     declared repository at a path naming its sha256 in a test-x86_64 leg whose entry's
#     env_inherit holds LEGION_TEST_OMP and in no other leg, whatever its labels, exported to the
#     ordinary run, its files read with one cquery expression (the stand-in refuses two, as Bazel
#     does), a failed build and a row with no sha256 refused by name; gh_read_test's
#     real Runner.Worker case, run where the part holds that target and not otherwise, a failure
#     refused by name; no git call at all, so no fetch, where a target of the part links the
#     contract order or the part holds the worker image's target, since the leg's history step
#     fetched HEAD's history; the contract-order stamp, where a target of the part links it and
#     not otherwise, its two options in the frozen runtime.bazelrc; and the usage errors.
#
# Bazel, Docker, Git and Go are stand-ins, written below, on PATH ahead of everything else; jq,
# sha256sum and the rest are the machine's. The checkout the script runs in is written here under
# $TMPDIR (mktemp -d honours it): ci-leg.sh and its helpers beside a ci.yaml, ci-images.yaml and
# ci-tools.yaml of fixed text, a tools directory and a packages/envoy directory; gh-read.test.sh
# there is a stand-in too. Validate's real-git cases make their own checkouts, with the real git
# and the real fetch-main-history.sh.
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
trap 'chmod -R u+w -- "$work"; rm -rf "$work"' EXIT

# has <text> <line>: true when the text holds the line whole.
has() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }
# count <text> <fixed string>: the lines that hold it.
count() { grep -cF -- "$2" <<<"$1" || true; }

head_sha=0123456789abcdef0123456789abcdef01234567
base_sha=89abcdef0123456789abcdef0123456789abcdef
previous_sha=fedcba9876543210fedcba9876543210fedcba98
root="$work/root"
mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/tools" "$root/packages/envoy"
cp "$script_dir/ci-leg.sh" "$script_dir/dispatch-browser-runtime-inputs.sh" "$script_dir/base-tool.sh" \
  "$script_dir/leg-evidence.sh" "$script_dir/leg-failed-targets.sh" "$root/.github/scripts/"
printf 'name: CI\n' > "$root/.github/workflows/ci.yaml"
printf 'images: {}\n' > "$root/.github/ci-images.yaml"
printf 'tools: {}\n' > "$root/.github/ci-tools.yaml"
printf '# comment\nbuild:ci --lockfile_mode=error\n' > "$root/.bazelrc"

reader=
if [ -n "${CI_LEG_TEST_BAZEL_CACHE:-}" ]; then
  reader="$script_dir/../../$CI_LEG_TEST_BAZEL_CACHE"
  [[ $CI_LEG_TEST_BAZEL_CACHE != /* ]] || reader=$CI_LEG_TEST_BAZEL_CACHE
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

# The ordinary run's flag that keeps Bazel from restarting the whole command after a lost input,
# which would truncate its BEP file (.bazelrc's build:ci --rewind_lost_inputs recovers the input).
lost_flags="--experimental_remote_cache_eviction_retries=0"
# The filters the ordinary run adds on the manifest's route pull_request (ci-leg.sh's
# cmd_ordinary), which hold Bazel to the fast tests targets.py selects there; select_leg's
# manifest takes that route unless a case's edit names another.
fast_flags="--test_timeout_filters=short,moderate --test_tag_filters=-external"

# The stand-in Bazel. It logs each call's arguments to $STUB_LOG, one line each, and after a test
# command the fuzz and property variables, LEGION_BASE_SHA, GITHUB_EVENT_NAME and CI_COMPARISON_KIND of its environment
# on one line, its two image variables on the next, LEGION_ENVOY_STACK_BIN on a third,
# LEGION_TEST_OMP on a fourth, the registry's three variables on a fifth and
# LEGION_PREVIOUS_RELEASE_SHA on a sixth, and answers:
#   test  copies $STUB_ORDINARY_BEP or $STUB_FRESH_BEP, chosen by the directory of
#         --build_event_json_file, to that file when set, and exits $STUB_ORDINARY_EXIT or
#         $STUB_FRESH_EXIT (0 by default); with no BEP file, an image build of prepare's, it exits
#         1 when its target is $STUB_FAILING_BUILD and 0 otherwise; with $STUB_ORDINARY_STALL set,
#         the ordinary run stalls as an interrupted client does (its comment below says how);
#   run //tools/bazelci/cmd/runtime-inputs -- services ... --bazelrc PATH
#         writes the two service identities to PATH as runtime-inputs does;
#   build //tools/bazelci/cmd/runtime-inputs, info execution_root and cquery --output=files of
#         it   name $work/execroot's stand-in runtime-inputs program (below), which the browser
#         service step runs itself;
#   build //bazel/tools:omp //bazel/tools:omp_row, info output_base and cquery --output=files of
#         set(//bazel/tools:omp //bazel/tools:omp_row)   name the Oh My Pi repository under
#         $STUB_OUTPUT_BASE: its bin/omp and its ci_tools_row.txt, in external/$STUB_OMP_REPO
#         (+_repo_rules2+omp_linux_amd64 by default, the name Bazel 8.9.0 gives it);
#   build //bazel/go:test2json   writes the stand-in test2json, which prints that it ran, under
#         bazel-bin (info bazel-bin names $RUNNER_TEMP/fake-bazel-bin);
#   cquery, as Bazel's, reads one expression and exits 2 for more than one argument that is not
#         an option (Bazel: "unexpected token ... after query expression");
#   build exits 1 when any of its targets is $STUB_FAILING_BUILD;
#   build and run fail with a compile error where the directory they run in is $STUB_UNBUILDABLE,
#         as Bazel's build of a tool fails in a tree whose packages do not compile; a run of
#         bazel-cache or merge-bot-check first logs `run <target> in <directory>`;
#   run //bazel/tools:publish_bun_checkout   prints that it published;
#   run //tools/bazelci/cmd/bazel-cache -- verdict ... BEP
#         runs $STUB_READER where the harness has the real reader, else prints
#         $STUB_VERDICTS/<the BEP's BuildStarted uuid>.json with $STUB_TEST_WORK_JSON when set;
#   run //tools/bazelci/cmd/bazel-cache -- daily ...
#         prints `same <label>` for each --target and exits $STUB_DAILY_EXIT (0 by default);
#   run //packages/envoy/cmd/merge-bot-check -- failed-targets ... --out FILE
#         writes a version-1 file to FILE;
#   clean --expunge and shutdown   do nothing;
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
# In a stall (STUB_ORDINARY_STALL set), SIGINT is trapped before anything else runs, so a step's
# signal or deadline finds the trap as soon as this process has started; the stall below says what
# each SIGINT does.
ints=0 cancelled='' bep=''
interrupted() {
  ints=$((ints + 1))
  # The first SIGINT's time, on the clock the harness took the launch's: when it was handled.
  [ "$ints" -ne 1 ] || printf '%s\n' "$EPOCHREALTIME" > "$STUB_ORDINARY_STALL/sigint_at"
  echo "SIGINT $ints" >> "$STUB_ORDINARY_STALL/signals"
  [ -z "$bep" ] || printf '{"id":{"progress":{"opaqueCount":%s}},"progress":{"stderr":"Bazel caught interrupt signal' "$ints" >> "$bep"
  if [ -z "$cancelled" ]; then
    cancelled=$((SECONDS + ${STUB_CANCEL_SECONDS:-2}))
  elif [ "$ints" -eq 2 ] && [ -n "${STUB_END_AT_SECOND:-}" ]; then
    cancelled=$SECONDS
  fi
}
[ -z "${STUB_ORDINARY_STALL:-}" ] || trap interrupted INT
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_LOG"
# With $STUB_LOCK_HELD naming a file that holds a live process's pid, that process holds the leg's
# server's command lock, as a server still running a command whose client went away does. A call
# on that server (any but one on a --output_base of its own, which is another server) waits for
# the holder to end, as Bazel's client does, and then goes on; Bazel would wait without end, and
# the stand-in gives up after $STUB_LOCK_WAIT seconds (60 by default) and exits 37, the harness's
# own bound. A call whose startup options say --noblock_for_lock exits 9 at once with Bazel
# 8.9.0's line.
holder=
if [ -n "${STUB_LOCK_HELD:-}" ] && [ -s "$STUB_LOCK_HELD" ] && [[ "$*" != *--output_base=* ]]; then
  holder=$(< "$STUB_LOCK_HELD")
  kill -0 "$holder" 2> /dev/null || holder=
fi
if [ -n "$holder" ]; then
  noblock=false
  for option in "$@"; do
    [ "${option#--}" != "$option" ] || break
    [ "$option" != --noblock_for_lock ] || noblock=true
  done
  if [ "$noblock" = true ]; then
    echo "Another command (pid=$holder) is running. Exiting immediately." >&2
    exit 9
  fi
  echo "Another command (pid=$holder) is running. Waiting for it to complete on the server (server_pid=$holder)..." >&2
  printf 'lock-wait %s\n' "$*" >> "$STUB_LOG"
  waited=0
  while kill -0 "$holder" 2> /dev/null; do
    if [ "$waited" -ge "$((${STUB_LOCK_WAIT:-60} * 10))" ]; then
      echo "stand-in bazel: the harness's own bound on the wait passed" >&2
      exit 37
    fi
    sleep 0.1
    waited=$((waited + 1))
  done
fi
while [ "$#" -gt 0 ] && [ "${1#--}" != "$1" ]; do shift; done
command=$1
shift
case "$command" in
  shutdown | clean) ;;
  build)
    if [ "$PWD" = "${STUB_UNBUILDABLE:-}" ]; then
      echo "stand-in bazel: $*: a package it depends on does not compile" >&2
      echo "ERROR: Build did NOT complete successfully" >&2
      exit 1
    fi
    if [ -n "${STUB_FAILING_BUILD:-}" ]; then
      for target in "$@"; do
        if [ "$target" = "$STUB_FAILING_BUILD" ]; then
          echo "stand-in bazel: the build of $target failed" >&2
          exit 1
        fi
      done
    fi
    mkdir -p "$RUNNER_TEMP/fake-bazel-bin/packages/envoy/envoy_stack_binaries"
    for name in natsd fixturebuckets listener; do
      printf '#!/bin/sh\n' > "$RUNNER_TEMP/fake-bazel-bin/packages/envoy/envoy_stack_binaries/$name"
      chmod +x "$RUNNER_TEMP/fake-bazel-bin/packages/envoy/envoy_stack_binaries/$name"
    done
    mkdir -p "$RUNNER_TEMP/fake-bazel-bin/bazel/go"
    rm -f "$RUNNER_TEMP/fake-bazel-bin/bazel/go/test2json"
    printf '#!/bin/sh\necho "stand-in test2json $*"\n' > "$RUNNER_TEMP/fake-bazel-bin/bazel/go/test2json"
    # Read-only, as Bazel leaves its outputs.
    chmod 0555 "$RUNNER_TEMP/fake-bazel-bin/bazel/go/test2json"
    ;;
  info)
    case "${!#}" in
      bazel-bin) printf '%s\n' "$RUNNER_TEMP/fake-bazel-bin" ;;
      execution_root) printf '%s\n' "$STUB_EXECROOT" ;;
      output_base) printf '%s\n' "$STUB_OUTPUT_BASE" ;;
      release) echo "release 8.9.0" ;;
      *) exit 2 ;;
    esac
    ;;
  cquery)
    expressions=()
    for argument in "$@"; do
      case "$argument" in --*) ;; *) expressions+=("$argument") ;; esac
    done
    if [ "${#expressions[@]}" -ne 1 ]; then
      echo "stand-in bazel: ERROR: unexpected token '${expressions[1]:-}' after query expression '${expressions[0]:-}'" >&2
      exit 2
    fi
    case "${expressions[0]}" in
      "set(//bazel/tools:omp //bazel/tools:omp_row)")
        repo=external/${STUB_OMP_REPO:-+_repo_rules2+omp_linux_amd64}
        printf '%s\n' "$repo/bin/omp" "$repo/ci_tools_row.txt"
        ;;
      //tools/bazelci/cmd/runtime-inputs)
        echo bazel-out/bin/tools/bazelci/cmd/runtime-inputs/runtime-inputs_/runtime-inputs
        ;;
      *) exit 2 ;;
    esac
    ;;
  test)
    bep= patterns= uncached=false
    for argument in "$@"; do
      case "$argument" in
        --build_event_json_file=*) bep=${argument#*=} ;;
        --target_pattern_file=*) patterns=${argument#*=} ;;
        --nocache_test_results) uncached=true ;;
      esac
    done
    if [ -n "${STUB_BROWSER_RECOVERY:-}" ]; then
      selected=$(< "$patterns")
      printf '%s %s\n' "$uncached" "${selected//$'\n'/ }" >> "$RUNNER_TEMP/test-invocations"
      case "$uncached:$selected" in
        "false:""$(< "$RUNNER_TEMP/ci-targets/parts/test-browser-1.txt")")
          cp -- "$STUB_ORDINARY_BEP" "$bep"
          exit "${STUB_ORDINARY_EXIT:-0}"
          ;;
        true://packages/dispatch:e2e_firefox_alone)
          retry_exit=$(< "$STUB_BROWSER_RECOVERY/retry.status")
          if [ "$retry_exit" -eq 0 ]; then
            cached="$STUB_BROWSER_RECOVERY/testlogs/packages/dispatch/e2e_firefox_alone"
            chmod -R u+w -- "$cached"
            rm -rf -- "$cached"
            cp -R -- "$STUB_BROWSER_RECOVERY/firefox" "$cached"
          fi
          cp -- "$STUB_BROWSER_RECOVERY/retry.json" "$bep"
          exit "$retry_exit"
          ;;
        *) echo "unexpected browser test invocation: $uncached:$selected" >&2; exit 2 ;;
      esac
    fi
    printf 'env LEGION_RUN_FUZZ_ITERS=%s LEGION_KEPT_PROPERTY_RUNS=%s LEGION_BASE_SHA=%s GITHUB_EVENT_NAME=%s CI_COMPARISON_KIND=%s\n' \
      "${LEGION_RUN_FUZZ_ITERS-unset}" "${LEGION_KEPT_PROPERTY_RUNS-unset}" "${LEGION_BASE_SHA-unset}" \
      "${GITHUB_EVENT_NAME-unset}" "${CI_COMPARISON_KIND-unset}" >> "$STUB_LOG"
    printf 'images ENVOY_SMOKE_IMAGE=%s ENVOY_SMOKE_HELD_PORT_IMAGE=%s\n' \
      "${ENVOY_SMOKE_IMAGE-unset}" "${ENVOY_SMOKE_HELD_PORT_IMAGE-unset}" >> "$STUB_LOG"
    printf 'stack LEGION_ENVOY_STACK_BIN=%s\n' "${LEGION_ENVOY_STACK_BIN-unset}" >> "$STUB_LOG"
    printf 'omp LEGION_TEST_OMP=%s\n' "${LEGION_TEST_OMP-unset}" >> "$STUB_LOG"
    printf 'registry REGISTRY_MODE=%s REGISTRY_HEAD_SHA=%s REGISTRY_BASE_SHA=%s\n' \
      "${REGISTRY_MODE-unset}" "${REGISTRY_HEAD_SHA-unset}" "${REGISTRY_BASE_SHA-unset}" >> "$STUB_LOG"
    printf 'previous LEGION_PREVIOUS_RELEASE_SHA=%s\n' "${LEGION_PREVIOUS_RELEASE_SHA-unset}" >> "$STUB_LOG"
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
    if [ -n "${STUB_ORDINARY_STALL:-}" ] && [ "${bep##*/ordinary/}" = bep.json ]; then
      # A client that stalls, as Bazel's does: it writes its PID and one whole BEP line, then waits.
      # Each SIGINT is logged and cuts a line of the BEP short, as an interrupted client leaves it;
      # each of the first two only cancels the run, and the client exits 8, Bazel's interrupted (a
      # third would kill its server hard, and is only logged). The run ends $STUB_CANCEL_SECONDS
      # (2 by default) after the first SIGINT, or, where $STUB_END_AT_SECOND is set, at the second
      # SIGINT, so a case that sends two signals need not time the client's exit between them; and
      # where $STUB_HOLD names a file, not before that file exists, so the harness can keep it
      # running past a signal it is still to forward. It never outlives 300 s, so a broken step
      # that never signals it leaves it no longer. It writes the time it started, ready_at, on the
      # clock the harness took the launch's.
      trap 'echo SIGTERM >> "$STUB_ORDINARY_STALL/signals"' TERM
      printf '%s\n' '{"id":{"started":{}},"started":{"uuid":"stalled-run","command":"test"}}' > "$bep"
      printf '%s\n' "$EPOCHREALTIME" > "$STUB_ORDINARY_STALL/ready_at"
      echo "$$" > "$STUB_ORDINARY_STALL/pid"
      until { [ -n "$cancelled" ] && [ "$SECONDS" -ge "$cancelled" ] && { [ -z "${STUB_HOLD:-}" ] || [ -e "$STUB_HOLD" ]; }; } ||
        [ "$SECONDS" -ge 300 ]; do
        sleep 0.2
      done
      [ -n "$cancelled" ] || echo "no SIGINT in 300 s" >> "$STUB_ORDINARY_STALL/signals"
      exit 8
    fi
    [ -z "$source" ] || cp "$source" "$bep"
    if [ -n "${STUB_SERVER_LEFT:-}" ] && [ "${bep##*/ordinary/}" = bep.json ]; then
      # A client that lost its server: a stand-in server, whose command line names the output base
      # as Bazel's does, is left holding the leg's lock ($STUB_LOCK_HELD), with its pid recorded
      # where Bazel records it.
      mkdir -p "$STUB_OUTPUT_BASE/server"
      if [ -n "${STUB_SERVER_GROUP:-}" ]; then
        # As Bazel's daemonize does: the server leads a session and process group of its own
        # (setsid), and here a child of it runs in that group.
        rm -f "$STUB_OUTPUT_BASE/server/server.pid.txt" "$STUB_OUTPUT_BASE/server/child.pid" "$STUB_OUTPUT_BASE/server/child.pgid"
        setsid -f bash -c 'sleep 300 < /dev/null > /dev/null 2>&1 & echo "$!" > "$1/server/child.pid"
          ps -o pgid= -p "$!" | tr -d " " > "$1/server/child.pgid"
          echo "$$" > "$1/server/server.pid.txt"; exec -a "bazel(stand-in server) --output_base=$1" sleep 300' \
          _ "$STUB_OUTPUT_BASE" < /dev/null > /dev/null 2>&1
        tries=0
        until [ -s "$STUB_OUTPUT_BASE/server/server.pid.txt" ] && [ -s "$STUB_OUTPUT_BASE/server/child.pid" ]; do
          [ "$tries" -lt 200 ] || { echo "stand-in bazel: the stand-in server did not start" >&2; exit 2; }
          sleep 0.05
          tries=$((tries + 1))
        done
        cp "$STUB_OUTPUT_BASE/server/server.pid.txt" "$STUB_LOCK_HELD"
      else
        (exec -a "bazel(stand-in server) --output_base=$STUB_OUTPUT_BASE" sleep 300) < /dev/null > /dev/null 2>&1 &
        echo "$!" > "$STUB_OUTPUT_BASE/server/server.pid.txt"
        echo "$!" > "$STUB_LOCK_HELD"
      fi
      echo "Server terminated abruptly (error code: 1, error message: 'Server sendMessage() failed with Error')" >&2
    fi
    # The kernel's out-of-memory killer ending a process while the run lasts, as when it kills the
    # compiler rules_go's builder runs: each count the step reads rises by STUB_OOM_KILLS.
    if [ -n "${STUB_OOM_KILLS:-}" ] && [ "${bep##*/ordinary/}" = bep.json ]; then
      for counts in "${CI_LEG_VMSTAT:-}" "${CI_LEG_MEMORY_EVENTS:-}"; do
        [ -f "$counts" ] || continue
        awk -v n="$STUB_OOM_KILLS" '$1 == "oom_kill" { $2 += n } { print }' "$counts" > "$counts.new"
        mv "$counts.new" "$counts"
      done
    fi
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
      //tools/bazelci/cmd/bazel-cache | //packages/envoy/cmd/merge-bot-check)
        printf 'run %s in %s\n' "$target" "$PWD" >> "$STUB_LOG"
        ;;
    esac
    if [ "$PWD" = "${STUB_UNBUILDABLE:-}" ]; then
      echo "stand-in bazel: $target: a package it depends on does not compile" >&2
      echo "ERROR: Build did NOT complete successfully" >&2
      exit 1
    fi
    case "$target" in
      //tools/bazelci/cmd/runtime-inputs)
        rc=
        while [ "$#" -gt 0 ]; do
          [ "$1" != --bazelrc ] || rc=$2
          shift
        done
        printf 'test:ci --test_env=LEGION_SERVICE_IMAGES=v1:sha256:%064d\ntest:ci --test_env=LEGION_SERVICE_SETTINGS=v1:sha256:%064d\n' 1 2 > "$rc"
        ;;
      //bazel/tools:publish_bun_checkout) echo "stand-in bazel: published @bun_checkout" ;;
      //tools/bazelci/cmd/bazel-cache)
        case "$1" in
          verdict)
            [ -z "${STUB_READER:-}" ] || exec "$STUB_READER" "$@"
            if [ -n "${STUB_BROWSER_RECOVERY:-}" ]; then
              jq -s '
                [.[] | select(.id.testResult) | {label: .id.testResult.label, complete: true,
                  outcome: (if .testResult.status == "PASSED" then "PASS" else "FAIL" end), reasons: []}]
                | {targets: ., complete: true, reasons: [],
                   outcome: (if any(.[]; .outcome == "FAIL") then "FAIL" else "PASS" end)}
              ' "${!#}"
              exit
            fi
            uuid=$(jq -r 'select(.started) | .started.uuid' "${!#}")
            jq --argjson work "${STUB_TEST_WORK_JSON:-null}" '.test_work = $work' "$STUB_VERDICTS/$uuid.json"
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
      //packages/envoy/cmd/merge-bot-check)
        file=
        while [ "$#" -gt 0 ]; do
          [ "$1" != --out ] || file=$2
          shift
        done
        printf '{"version":1}\n' > "$file"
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
  *) echo "stand-in bazel: no answer for $command" >&2; exit 2 ;;
esac
STUB
# The stand-in runtime-inputs program the stand-in Bazel's execution root holds: it logs its
# arguments, the directory it runs in and the two browser variables to $STUB_LOG, then exits
# $STUB_BROWSER_EXIT where set, else prints $STUB_BROWSER_OUTPUT, the two identity assignments
# where unset.
mkdir -p "$work/execroot/bazel-out/bin/tools/bazelci/cmd/runtime-inputs/runtime-inputs_"
cat > "$work/execroot/bazel-out/bin/tools/bazelci/cmd/runtime-inputs/runtime-inputs_/runtime-inputs" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf 'runtime-inputs %s in %s BROWSER_IMAGE=%s BROWSER_CONTAINER_OPTIONS=%s\n' "$*" "$PWD" \
  "${BROWSER_IMAGE-unset}" "${BROWSER_CONTAINER_OPTIONS-unset}" >> "$STUB_LOG"
if [ -n "${STUB_BROWSER_EXIT:-}" ]; then
  echo "runtime-inputs: browser runtime input is missing or empty: packages/contracts/dist" >&2
  exit "$STUB_BROWSER_EXIT"
fi
printf '%s' "${STUB_BROWSER_OUTPUT-$(printf 'LEGION_SERVICE_IMAGES=v1:sha256:%064d\nLEGION_SERVICE_SETTINGS=v1:sha256:%064d\n' 3 4)}"
printf '\n'
STUB
chmod +x "$work/execroot/bazel-out/bin/tools/bazelci/cmd/runtime-inputs/runtime-inputs_/runtime-inputs"
# The stand-in output base's Oh My Pi repositories: the pinned one, an executable bin/omp beside a
# lib/ file the archive also holds and the row bazel/ci_tools.bzl writes (<pin> <version>
# <sha256>), and one whose row names no sha256.
omp_digest=$(printf '%064d' 5 | tr 0 a)
for repo in +_repo_rules2+omp_linux_amd64 omp_bad_row; do
  mkdir -p "$work/output_base/external/$repo/bin" "$work/output_base/external/$repo/lib"
  printf '#!/bin/sh\necho omp\n' > "$work/output_base/external/$repo/bin/omp"
  chmod +x "$work/output_base/external/$repo/bin/omp"
  printf 'asset\n' > "$work/output_base/external/$repo/lib/asset.txt"
done
printf 'github:can1357/oh-my-pi@18.18.6 18.18.6 %s\n' "$omp_digest" > "$work/output_base/external/+_repo_rules2+omp_linux_amd64/ci_tools_row.txt"
printf 'github:can1357/oh-my-pi@18.18.6 18.18.6\n' > "$work/output_base/external/omp_bad_row/ci_tools_row.txt"
# The stand-in Docker: logs each call to $STUB_DOCKER_LOG and answers an `image inspect` of a
# built image: its ID and platform, linux/amd64 unless $STUB_IMAGE_PLATFORM names another, and no
# such image (exit 1) where $STUB_IMAGE_MISSING is set.
cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_DOCKER_LOG"
case "$*" in
  "image inspect --format {{.Id}} {{.Os}}/{{.Architecture}} "*)
    if [ -n "${STUB_IMAGE_MISSING:-}" ]; then
      echo "Error response from daemon: No such image: ${!#}" >&2
      exit 1
    fi
    printf 'sha256:%064d %s\n' 7 "${STUB_IMAGE_PLATFORM:-linux/amd64}"
    ;;
  *) echo "stand-in docker: no answer for $*" >&2; exit 2 ;;
esac
STUB
# The stand-in Git: logs each call to $STUB_GIT_LOG and answers what validate asks of the leg's
# checkout: whether it is shallow ($STUB_SHALLOW, false unless a case says otherwise), whether it
# holds a commit, the change base or the previous release ($STUB_COMMIT_MISSING names one it does
# not hold), whether that base is an ancestor of the commit the leg tests ($STUB_ANCESTOR_EXIT, 0
# unless a case says otherwise), and ci-leg.sh's update-ref; and, for failed-targets, a detached
# worktree added (an empty directory) and removed. A git call no step of the leg makes is an error,
# so a step that fetched would fail the case rather than pass it.
cat > "$work/bin/git" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STUB_GIT_LOG"
case "$*" in
  "rev-parse --is-shallow-repository") echo "${STUB_SHALLOW:-false}" ;;
  "cat-file -e "*)
    [ -z "${STUB_COMMIT_MISSING:-}" ] || [ "$*" != "cat-file -e $STUB_COMMIT_MISSING^{commit}" ]
    ;;
  "merge-base --is-ancestor "*) exit "${STUB_ANCESTOR_EXIT:-0}" ;;
  "update-ref refs/remotes/origin/main "*) ;;
  "worktree add --quiet --detach "*) mkdir -p "$5" ;;
  "worktree remove --force "*) rm -rf "$4" ;;
  *) echo "stand-in git: no answer for $*" >&2; exit 2 ;;
esac
STUB
# The stand-in Go logs the directory it runs in and its arguments to $STUB_GO_LOG.
cat > "$work/bin/go" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s %s\n' "$(basename "$PWD")" "$*" >> "$STUB_GO_LOG"
STUB
chmod +x "$work/bin/bazel" "$work/bin/docker" "$work/bin/git" "$work/bin/go"
# The stand-in gh-read.test.sh (--runner-worker) and dispatch-e2e-prepare.sh log their name and
# arguments to $STUB_SCRIPT_LOG, one line, and exit 1 when its name is $STUB_FAILING_SCRIPT, else 0.
for name in gh-read.test.sh dispatch-e2e-prepare.sh; do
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
    STUB_INHERITS STUB_GRAPH STUB_FAILING_BUILD STUB_FAILING_SCRIPT STUB_SHALLOW STUB_COMMIT_MISSING STUB_ANCESTOR_EXIT CI_LEG_FRESH \
    STUB_TEST_WORK_JSON LEGION_RUN_FUZZ_ITERS LEGION_KEPT_PROPERTY_RUNS \
    CI_LEG_MACHINE_SNAPSHOT STUB_IMAGE_PLATFORM STUB_IMAGE_MISSING STUB_BROWSER_EXIT STUB_BROWSER_OUTPUT \
    BROWSER_IMAGE BROWSER_CONTAINER_OPTIONS STUB_OMP_REPO STUB_ORDINARY_STALL STUB_CANCEL_SECONDS \
    STUB_END_AT_SECOND STUB_HOLD CI_LEG_DEADLINE_MARGIN_SECONDS ends_by deadline_at leftovers_by \
    CI_LEG_VMSTAT CI_LEG_MEMORY_EVENTS STUB_OOM_KILLS STUB_UNBUILDABLE \
    STUB_LOCK_HELD STUB_LOCK_WAIT STUB_SERVER_LEFT STUB_SERVER_GROUP
  unset STUB_BROWSER_RECOVERY
  # No case runs the real planted kill (sudo systemd-run): a case that reads the counts names its own.
  export CI_LEG_OOM_CONTROL=:
  event=pull_request
  ref=refs/pull/7/merge
  actions=true
  daily_pair=
}

# select_leg <job> <leg> <labels JSON> [<daily JSON>] [<jq edit of the manifest>]: the targets
# artifact of this run: selection.json, with that leg's entry (its test step limit 30 minutes)
# and an empty leg 9 of the same job, the leg's part file, its labels one a line, base.txt and
# previous-release.txt.
select_leg() {
  local job=$1 leg=$2 labels=$3 daily=${4:-[]} edit=${5:-.}
  jq -n --arg head "$head_sha" --arg job "$job" --arg leg "$leg" --argjson labels "$labels" --argjson daily "$daily" '
    {run_id: "4711", run_attempt: "2", head_sha: $head, route: "pull_request", complete: true,
     legs: {($job): {
       ($leg): {labels: $labels, bun_checkout: false, playwright: false, dispatch_host: false,
                machine_watch: false, dispatch_build_cache: false, docker: false, env_inherit: [], daily: $daily,
                step_minutes: 30},
       "9": {labels: [], bun_checkout: false, playwright: false, dispatch_host: false,
             machine_watch: false, dispatch_build_cache: false, docker: false, env_inherit: [], daily: [],
             step_minutes: 30}}}}' |
    jq "$edit" > "$temp/ci-targets/selection.json"
  jq -r '.[]' <<<"$labels" > "$temp/ci-targets/parts/$job-$leg.txt"
  printf '%s\n' "$base_sha" > "$temp/ci-targets/base.txt"
  printf '%s\n' "$previous_sha" > "$temp/ci-targets/previous-release.txt"
}

# leg <argument>...: runs ci-leg.sh as run 4711 attempt 2 of $head_sha, with the stand-ins and no
# image, stack or Oh My Pi variable but what the script exports; stdout in $out, stderr in $err, exit status
# in $status, and the calls so far of Bazel in $calls, of Docker in $docker_calls, of Git in
# $git_calls, of Go in $go_calls and of the two stand-in scripts in $script_calls.
leg() {
  status=0
  out=$(env -u ENVOY_SMOKE_IMAGE -u ENVOY_SMOKE_HELD_PORT_IMAGE -u LEGION_ENVOY_STACK_BIN -u LEGION_TEST_OMP RUNNER_TEMP="$temp" GITHUB_RUN_ID=4711 \
    GITHUB_RUN_ATTEMPT=2 GITHUB_SHA="$head_sha" GITHUB_EVENT_NAME="$event" GITHUB_REF="$ref" CI_DAILY_PAIR="$daily_pair" \
    GITHUB_ACTIONS="$actions" PATH="$work/bin:$PATH" STUB_LOG="$temp/bazel.log" STUB_DOCKER_LOG="$temp/docker.log" \
    STUB_GIT_LOG="$temp/git.log" STUB_GO_LOG="$temp/go.log" STUB_SCRIPT_LOG="$temp/scripts.log" \
    STUB_VERDICTS="$work/verdicts" STUB_READER="$reader" STUB_EXECROOT="$work/execroot" STUB_OUTPUT_BASE="$work/output_base" \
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

browser_label() { printf '//packages/dispatch:e2e_%s_alone' "$1"; }

# browser_events <project> <status> <local|remote|executed>: target events from one Bazel test.
browser_events() {
  local project=$1
  jq -nc --arg label "$(browser_label "$project")" --arg status "$2" --arg cache "$3" \
    --arg log "file://$temp/testlogs/packages/dispatch/e2e_${project}_alone/test.log" '
    {label: $label, configuration: {id: "browser-config"}} as $target
    | ($target + {run: 1, shard: 1, attempt: 1}) as $attempt
    | {id: {targetConfigured: {label: $label}}, children: [{targetCompleted: $target}],
       configured: {targetKind: "sh_test rule", testSize: "MEDIUM"}},
      {id: {targetCompleted: $target}, children: [{testResult: $attempt}, {testSummary: $target}],
       completed: {success: true}},
      {id: {testResult: $attempt}, testResult: {status: $status, testAttemptDurationMillis: "1000",
       cachedLocally: ($cache == "local"), executionInfo: {cachedRemotely: ($cache == "remote")},
       testActionOutput: [{name: "test.log", uri: $log}]}},
      {id: {testSummary: $target}, testSummary: {overallStatus: $status, totalRunCount: 1,
      runCount: 1, shardCount: 1, attemptCount: 1, totalNumCached: (if $cache == "executed" then 0 else 1 end)}}'
}

browser_outputs() {
  local dir=$1 project=$2
  mkdir -p "$dir/test.outputs/"{blob-report,rows}
  printf 'fixture report\n' > "$dir/test.outputs/blob-report/report-alone-$project-alone.zip"
  printf '3\n' > "$dir/test.outputs/rows/alone-$project-alone.txt"
}

browser_cache_leg() {
  local sibling=$1 missing=${2:-both} retry=${3:-passed}
  local projects=(firefox webkit) project labels expected_status=0 retry_exit=0
  if [ "$sibling" = failed ]; then
    projects+=(chromium)
    expected_status=1
  fi
  [ "$retry" = passed ] || expected_status=1
  labels=$(printf '//packages/dispatch:e2e_%s_alone\n' "${projects[@]}" | jq -R . | jq -s .)
  select_leg test-browser 1 "$labels"
  printf '%s\n' "${projects[@]}" | jq -Rn '
    {targets: [inputs | {label: ("//packages/dispatch:e2e_" + . + "_alone"), project: (. + "-alone")}]}
  ' > "$temp/ci-targets/browser-expected.json"
  local logs="$temp/testlogs/packages/dispatch"
  for project in "${projects[@]}"; do
    mkdir -p "$logs/e2e_${project}_alone"
    printf 'original %s log\n' "$project" > "$logs/e2e_${project}_alone/test.log"
  done
  browser_outputs "$logs/e2e_webkit_alone" webkit
  if [ "$missing" != both ]; then
    local firefox="$logs/e2e_firefox_alone"
    browser_outputs "$firefox" firefox
    case "$missing" in
      count) rm "$firefox/test.outputs/rows/alone-firefox-alone.txt" ;;
      blob) rm "$firefox/test.outputs/blob-report/report-alone-firefox-alone.zip" ;;
      neither) ;;
    esac
  fi
  browser_outputs "$temp/firefox" firefox
  printf 'rerun firefox log\n' > "$temp/firefox/test.log"
  if [ "$retry" = passed ]; then
    chmod -R a-w -- "$logs"/e2e_* "$temp/firefox"
  fi
  {
    echo '{"id":{"started":{}},"started":{"uuid":"first-browser-run","command":"test"}}'
    browser_events firefox PASSED remote
    browser_events webkit PASSED local
    if [ "$sibling" = failed ]; then
      browser_events chromium FAILED executed
      echo '{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":3,"name":"TESTS_FAILED"}}}'
    else
      echo '{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}'
    fi
    echo '{"id":{"buildMetrics":{}},"lastMessage":true,"buildMetrics":{}}'
  } > "$temp/first.json"
  {
    echo '{"id":{"started":{}},"started":{"uuid":"retry-browser-run","command":"test"}}'
    case "$retry" in
      passed)
        browser_events firefox PASSED executed
        echo '{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}'
        ;;
      remote-error)
        retry_exit=34
        echo '{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":34,"name":"REMOTE_ERROR"}}}'
        ;;
      build-failed)
        retry_exit=1
        mkdir -p "$temp/bazel-out/_tmp/actions"
        printf 'firefox fixture: compilation failed\n' > "$temp/bazel-out/_tmp/actions/stderr-7"
        jq -nc --arg label "$(browser_label firefox)" --arg uri "file://$temp/bazel-out/_tmp/actions/stderr-7" '
          {label: $label, configuration: {id: "browser-config"}} as $target
          | ($target + {label: "//packages/dispatch:browser_fixture_dependency",
                        primaryOutput: "bazel-out/bin/firefox.o"}) as $action
          | {message: "compile failed", spawn: {code: "NON_ZERO_EXIT", spawnExitCode: 1}} as $detail
          | {id: {targetConfigured: {label: $label}}, children: [{targetCompleted: $target}],
             configured: {targetKind: "sh_test rule", testSize: "MEDIUM"}},
            {id: {actionCompleted: $action}, action: {exitCode: 1, type: "Compile", label: $action.label,
             stderr: {name: "stderr", uri: $uri}, failureDetail: $detail}},
            {id: {targetCompleted: $target}, children: [{actionCompleted: $action}],
             completed: {failureDetail: $detail}},
            {id: {buildFinished: {}}, finished: {exitCode: {code: 1, name: "BUILD_FAILURE"}}}
        '
        ;;
    esac
    echo '{"id":{"buildMetrics":{}},"lastMessage":true,"buildMetrics":{}}'
  } > "$temp/retry.json"
  printf '%s\n' "$retry_exit" > "$temp/retry.status"
  export STUB_BROWSER_RECOVERY="$temp" STUB_ORDINARY_BEP="$temp/first.json" STUB_ORDINARY_EXIT=0
  if [ "$sibling" = failed ]; then export STUB_ORDINARY_EXIT=3; fi
  export BROWSER_IMAGE=browser-image BROWSER_CONTAINER_OPTIONS=''
  leg service test-browser 1
  check "the browser service step succeeds" "$(is "$status" 0)"
  leg ordinary test-browser 1
  printf '%s\n' "$out" "$err"
  check "the ordinary step leaves evidence for the verdict" "$(is "$status" 0)"
  leg evidence test-browser 1 ordinary
  if [ "$status" -ne 0 ]; then printf '%s\n' "$err"; fi
  check "the browser leg keeps its evidence" "$(is "$status" 0)"
  local readonly_logs
  readonly_logs=$(find "$temp/leg/ordinary/testlogs" -type f ! -perm -u+w -print)
  check "every copied browser log is owner-writable" "$(is "$readonly_logs" '')"
  leg verdict test-browser 1
  printf '%s\n' "$out" "$err"
  check "the leg verdict exits $expected_status" "$(is "$status" "$expected_status")"
  if [ "$sibling" = failed ]; then
    check "the verdict still names the failing sibling" "$(contains "$err" "$(browser_label chromium): FAIL")"
  fi
}

if [ "${1:-}" = --browser-cache-artifacts ]; then
  new_case "browser cache recovery artifacts"
  browser_cache_leg passed
  mkdir -p "$2/ci-targets" "$2/bazel-bep-test-browser-1"
  cp -R "$temp/ci-targets/." "$2/ci-targets/"
  cp -R "$temp/leg/." "$2/bazel-bep-test-browser-1/"
  summary "browser cache recovery artifact producer"
  exit 0
fi

for sibling in passed failed; do
  new_case "recover an incomplete cached browser pass; sibling $sibling"
  browser_cache_leg "$sibling"
  invocation=$(< "$temp/test-invocations")
  check "only the incomplete cached target reruns, in one invocation without test cache" \
    "$(is "$(printf '%s\n' "$invocation" | sed -n '2,$p')" "true $(browser_label firefox)")"
  ordinary="$temp/leg/ordinary"
  records=$(jq -rs 'map([.id.label, .status, .execution] | join(" ")) | sort | .[]' "$ordinary/test-results.jsonl")
  expected="$(browser_label firefox) PASSED executed"$'\n'"$(browser_label webkit) PASSED reused-local"
  if [ "$sibling" = failed ]; then
    expected="$(browser_label chromium) FAILED executed"$'\n'"$expected"
  fi
  check "results file has one final result per target, including its original siblings" "$(is "$records" "$expected")"
  for kind in testResult testSummary targetCompleted; do
    labels=$(jq -rs --arg kind "$kind" 'map(.id[$kind].label // empty) | sort | .[]' "$ordinary/bep.json")
    check "the merged build events have exactly one $kind per requested target" \
      "$(is "$labels" "$(LC_ALL=C sort "$temp/ci-targets/parts/test-browser-1.txt")")"
  done
  for entry in 'firefox rerun' 'webkit original'; do
    read -r project origin <<< "$entry"
    log="$ordinary/testlogs/packages/dispatch/e2e_${project}_alone/test.log"
    check "the $project evidence retains the $origin log" "$(is "$(cat "$log")" "$origin $project log")"
  done
  if [ "$sibling" = failed ]; then
    check "the failed sibling's log survives" \
      "$(is "$(cat "$ordinary/testlogs/packages/dispatch/e2e_chromium_alone/test.log")" 'original chromium log')"
  fi
  if [ "$sibling" = passed ]; then
    mkdir "$temp/records"
    cp -R "$temp/leg" "$temp/records/bazel-bep-test-browser-1"
    status=0
    out=$(bun "$script_dir/../../packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts" \
      --expected "$temp/ci-targets/browser-expected.json" --records "$temp/records" 2>&1) || status=$?
    printf '%s\n' "$out"
    check "the real browser reader accepts the artifacts of a passing leg" "$(is "$status" 0)"
  fi
done

for missing in blob count neither; do
  new_case "browser cache missing outputs: $missing"
  browser_cache_leg passed "$missing"
  invocations=$(< "$temp/test-invocations")
  expected=''
  if [ "$missing" != neither ]; then expected="true $(browser_label firefox)"; fi
  check "the second invocation exists only if a file is missing" \
    "$(is "$(printf '%s\n' "$invocations" | sed -n '2,$p')" "$expected")"
done

# The native verdict reader, not the direct-run status stand-in, owns failure classification.
if [ -n "$reader" ]; then
  new_case "an infrastructure exit on the browser rerun takes precedence over a failed sibling"
  browser_cache_leg failed both remote-error
  check "the verdict names the rerun remote error" "$(contains "$err" 'BuildFinished exit 34 (REMOTE_ERROR)')"
  check "the verdict records infrastructure exit 34" \
    "$(is "$(jq -r .infrastructure_exit "$temp/leg/ordinary/verdict.json")" 34)"
  check "ordinary status records the same infrastructure exit" "$(is "$(< "$temp/leg/ordinary/status")" 34)"

  new_case "a browser rerun that fails to build keeps the failed action's stderr"
  browser_cache_leg passed both build-failed
  target=$(jq -c --arg label "$(browser_label firefox)" \
    '.targets[] | select(.label == $label)' "$temp/leg/ordinary/verdict.json")
  check "the retried target is FAILED_TO_BUILD" "$(is "$(jq -r .status <<< "$target")" FAILED_TO_BUILD)"
  check "the verdict contains the rerun's stderr line" \
    "$(is "$(jq -r .failure.log <<< "$target")" 'firefox fixture: compilation failed')"
fi

if [ "${1:-}" = --browser-cache-tests ]; then
  summary "ci-leg.sh browser cache recovery"
  exit 0
fi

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
check "points origin/main at base.txt's commit" \
  "$(contains "$out" "the checkout holds the change base $base_sha under HEAD $head_sha, and origin/main is that base")"
leg service test-arm64 1
check "service exits 0" "$(is "$status" 0)"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "ordinary exits 0" "$(is "$status" 0)"
check "runs bazel test over attempt 1's part" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc test --config=ci $fast_flags $lost_flags --build_event_json_file=$temp/leg/ordinary/bep.json --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --target_pattern_file=$temp/ci-targets/parts/test-arm64-1.txt")"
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

new_case "a missing previous release in Actions, or a malformed one anywhere, fails by name"
select_leg test-arm64 1 '[]'
rm "$temp/ci-targets/previous-release.txt"
refused "no previous-release.txt" "no previous release: $temp/ci-targets/previous-release.txt is missing"
printf 'legion-envoy-v1.2.3\n' > "$temp/ci-targets/previous-release.txt"
refused "a tag for a commit" "malformed previous release: $temp/ci-targets/previous-release.txt holds \"legion-envoy-v1.2.3\", not one 40-hex commit id"
: > "$temp/ci-targets/previous-release.txt"
refused "an empty previous-release.txt" "malformed previous release: $temp/ci-targets/previous-release.txt holds \"\""
printf '%s\n%s\n' "$previous_sha" "$base_sha" > "$temp/ci-targets/previous-release.txt"
refused "two commits" "malformed previous release: $temp/ci-targets/previous-release.txt holds \"$previous_sha"
actions=false
printf 'main\n' > "$temp/ci-targets/previous-release.txt"
refused "a branch name outside Actions" "malformed previous release: $temp/ci-targets/previous-release.txt holds \"main\", not one 40-hex commit id"

new_case "outside Actions, the no-base fact reaches Bazel in place of LEGION_BASE_SHA, and origin/main stays"
actions=false
select_leg test-arm64 1 '["//:pass_test"]'
printf 'CI_COMPARISON_KIND=none\n' > "$temp/ci-targets/base.txt"
leg validate test-arm64 1
check "validate exits 0" "$(is "$status" 0)"
check "says the run has no base" "$(contains "$out" "no change base (CI_COMPARISON_KIND=none), so origin/main stays as it is")"
check "fetches no base and does not move origin/main" "$(is "$git_calls" "")"
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json" LEGION_BASE_SHA=$base_sha LEGION_PREVIOUS_RELEASE_SHA=$previous_sha
leg ordinary test-arm64 1
unset LEGION_BASE_SHA LEGION_PREVIOUS_RELEASE_SHA
check "Bazel's client environment holds the no-base fact and no LEGION_BASE_SHA, though the caller's had one" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=unset LEGION_KEPT_PROPERTY_RUNS=unset LEGION_BASE_SHA=unset GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=none")"
check "  and no LEGION_PREVIOUS_RELEASE_SHA, though the caller's had one and previous-release.txt names one" \
  "$(has "$calls" "previous LEGION_PREVIOUS_RELEASE_SHA=unset")"

new_case "registry range follows the event and the selected base"
select_leg test-arm64 1 '["//tools/moves/registry:registry_test"]'
leg service test-arm64 1
leg ordinary test-arm64 1
check "pull requests check the named head against the selected base" \
  "$(has "$calls" "registry REGISTRY_MODE=head REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=$base_sha")"
event=merge_group
leg ordinary test-arm64 1
check "merge groups check each commit in the merged range" \
  "$(has "$calls" "registry REGISTRY_MODE=merged-range REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=$base_sha")"
event=workflow_dispatch ref=refs/heads/main
leg ordinary test-arm64 1
check "a manual main run checks the merged range" \
  "$(has "$calls" "registry REGISTRY_MODE=merged-range REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=$base_sha")"
event=workflow_dispatch ref=refs/heads/feature
leg ordinary test-arm64 1
check "a branch dispatch checks its head" \
  "$(has "$calls" "registry REGISTRY_MODE=head REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=$base_sha")"
# The merge bot's push of its branch takes the group route (the manifest's route): a group's merged
# range, as a merge group's. A push of another branch, and a named job on the bot's ref, check
# their head.
route_to() {
  jq --arg route "$1" '.route = $route' "$temp/ci-targets/selection.json" > "$temp/routed.json"
  mv "$temp/routed.json" "$temp/ci-targets/selection.json"
}
route_to group
event=push ref=refs/heads/automation/merge-bot/0193b6c4-0000-7000-8000-000000000001/1
rm -f "$temp/bazel.log"
leg ordinary test-arm64 1
check "the merge bot's push of $ref checks the merged range" \
  "$(has "$calls" "registry REGISTRY_MODE=merged-range REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=$base_sha")"
event=push ref=refs/heads/feature
rm -f "$temp/bazel.log"
leg ordinary test-arm64 1
check "a push of another branch checks its head" \
  "$(has "$calls" "registry REGISTRY_MODE=head REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=$base_sha")"
route_to named
event=workflow_dispatch ref=refs/heads/automation/merge-bot/0193b6c4-0000-7000-8000-000000000001/1
rm -f "$temp/bazel.log"
leg ordinary test-arm64 1
check "a named job on the bot's ref checks its head" \
  "$(has "$calls" "registry REGISTRY_MODE=head REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=$base_sha")"
route_to group
ref=refs/heads/force-march/train-1
rm -f "$temp/bazel.log"
leg ordinary test-arm64 1
check "the group route on the train's ref checks its head" \
  "$(has "$calls" "registry REGISTRY_MODE=head REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=$base_sha")"
route_to pull_request
actions=false
printf 'CI_COMPARISON_KIND=none\n' > "$temp/ci-targets/base.txt"
export REGISTRY_BASE_SHA=stale
leg ordinary test-arm64 1
unset REGISTRY_BASE_SHA
check "a no-base run does not inherit a stale registry base" \
  "$(has "$calls" "registry REGISTRY_MODE=head REGISTRY_HEAD_SHA=$head_sha REGISTRY_BASE_SHA=unset")"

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
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=unset LEGION_KEPT_PROPERTY_RUNS=unset LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=unset")"

new_case "previous-release.txt's commit reaches Bazel as LEGION_PREVIOUS_RELEASE_SHA, in place of the caller's"
select_leg test-arm64 1 '["//:pass_test"]'
export LEGION_PREVIOUS_RELEASE_SHA=$base_sha
leg validate test-arm64 1
check "validate exits 0" "$(is "$status" 0)"
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
unset LEGION_PREVIOUS_RELEASE_SHA
check "ordinary exits 0" "$(is "$status" 0)"
check "the previous release reaches Bazel" "$(has "$calls" "previous LEGION_PREVIOUS_RELEASE_SHA=$previous_sha")"
check "  and the base beside it" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=unset LEGION_KEPT_PROPERTY_RUNS=unset LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=unset")"

# The merge bot's runner and a developer run the leg outside Actions, where no targets job may have
# written the file: only //packages/envoy:edited_migrations reads the variable, and it fails naming
# it (bazel/sh/checkout.sh), so the leg's other tests still run.
new_case "outside Actions, a missing previous-release.txt sends Bazel no LEGION_PREVIOUS_RELEASE_SHA, with one warning"
actions=false
select_leg test-arm64 1 '["//:pass_test"]'
rm "$temp/ci-targets/previous-release.txt"
leg validate test-arm64 1
check "validate exits 0" "$(is "$status" 0)"
check "warns once, naming the file and the target that fails without it" \
  "$(is "$(count "$err" "no previous release: $temp/ci-targets/previous-release.txt is missing, so LEGION_PREVIOUS_RELEASE_SHA is unset and //packages/envoy:edited_migrations fails naming it")" 1)"
check "asks git for the base alone" "$(is "$(count "$git_calls" "cat-file -e")" 1)"
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json" LEGION_PREVIOUS_RELEASE_SHA=$previous_sha
leg ordinary test-arm64 1
unset LEGION_PREVIOUS_RELEASE_SHA
check "ordinary exits 0" "$(is "$status" 0)"
check "Bazel's client environment holds no LEGION_PREVIOUS_RELEASE_SHA, though the caller's had one" \
  "$(has "$calls" "previous LEGION_PREVIOUS_RELEASE_SHA=unset")"
check "  and holds the base" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=unset LEGION_KEPT_PROPERTY_RUNS=unset LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=unset")"

# ------------------------------------------------------------------------ the base in the checkout

new_case "validate finds the change base under HEAD and the previous release in the checkout, fetches nothing, and points origin/main at the base"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "it reads that the checkout is whole, holds base.txt's commit under HEAD and previous-release.txt's commit, and sets origin/main to the base" \
  "$(is "$git_calls" "rev-parse --is-shallow-repository
cat-file -e $base_sha^{commit}
merge-base --is-ancestor $base_sha $head_sha
cat-file -e $previous_sha^{commit}
update-ref refs/remotes/origin/main $base_sha")"
check "says so" "$(contains "$out" "the checkout holds the change base $base_sha under HEAD $head_sha, and origin/main is that base")"

new_case "a shallow checkout, one the history step never ran in, fails validate by name, before an empty part's record"
select_leg test-browser 2 '[]'
export STUB_SHALLOW=true
leg validate test-browser 2
check "exits 1" "$(is "$status" 1)"
check "names the shallow checkout, the base and the step that fetches the history" \
  "$(contains "$err" "this checkout is shallow (git rev-parse --is-shallow-repository printed \"true\"), so its history ends at a cut and the change base $base_sha cannot be read in it: the leg's step \"Fetch HEAD's and main's history, without their files\" runs .github/scripts/fetch-main-history.sh before this one")"
check "asks git nothing more, and fetches nothing" "$(is "$git_calls" "rev-parse --is-shallow-repository")"
check "records no empty part" "$(is "$(test -e "$temp/leg/empty-part" && echo yes || echo no)" no)"

new_case "a change base the checkout does not hold fails validate by name"
select_leg test-arm64 1 '["//:pass_test"]'
export STUB_COMMIT_MISSING=$base_sha
leg validate test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the commit" "$(contains "$err" "the checkout holds no commit $base_sha, the change base the targets job's base.txt names")"
check "does not move origin/main" "$(is "$(count "$git_calls" "update-ref")" 0)"
check "fetches nothing" "$(is "$(count "$git_calls" "fetch")" 0)"

new_case "a change base that is no ancestor of HEAD fails validate by name, before an empty part's record"
select_leg test-browser 2 '[]'
export STUB_ANCESTOR_EXIT=1
leg validate test-browser 2
check "exits 1" "$(is "$status" 1)"
check "names the base and HEAD" \
  "$(contains "$err" "the change base $base_sha, which the targets job's base.txt names, is no ancestor of $head_sha, the commit this leg tests")"
check "does not move origin/main" "$(is "$(count "$git_calls" "update-ref")" 0)"
check "records no empty part" "$(is "$(test -e "$temp/leg/empty-part" && echo yes || echo no)" no)"

new_case "a git that cannot read the base's ancestry fails validate by name"
select_leg test-arm64 1 '["//:pass_test"]'
export STUB_ANCESTOR_EXIT=128
leg validate test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names git's answer" \
  "$(contains "$err" "git could not read whether the change base $base_sha is an ancestor of $head_sha (git merge-base --is-ancestor exited 128)")"
check "does not move origin/main" "$(is "$(count "$git_calls" "update-ref")" 0)"

new_case "a previous release the checkout does not hold fails validate by name"
select_leg test-arm64 1 '["//:pass_test"]'
export STUB_COMMIT_MISSING=$previous_sha
leg validate test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the commit and the file" \
  "$(contains "$err" "the checkout holds no commit $previous_sha, the previous release $temp/ci-targets/previous-release.txt names")"
check "does not move origin/main" "$(is "$(count "$git_calls" "update-ref")" 0)"
check "fetches nothing" "$(is "$(count "$git_calls" "fetch")" 0)"

# ------------------------------------------ the base after the group ahead merged, with real git
# Run 49732616412, #9758's merge group: its targets job wrote main's commit of that moment,
# 62dcd0c3, to base.txt; #9763's group ahead merged before the legs started, so main moved to that
# group's head, 31c43bc4, which is under this group's head. A leg that worked the base out again
# from main found 31c43bc4 and refused itself; a leg holds base.txt's commit. These cases run
# ci-leg.sh validate with the real git (no stand-in) in a checkout of a file:// origin made as a
# leg makes it: one commit deep, as actions/checkout leaves it, then the real fetch-main-history.sh,
# the leg's history step, with ci-leg.sh beside it.
real=$work/real-git
mkdir -p "$real"
rgit() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 command git -c user.name=fixture \
    -c user.email=fixture@example.com -c init.defaultBranch=main "$@"
}
rgit init -q --bare "$real/origin.git"
# GitHub serves any commit reachable from a ref by its sha, and a filtered fetch; a bare repository
# serves only its tips, and no filter, unless told otherwise.
rgit -C "$real/origin.git" config uploadpack.allowReachableSHA1InWant true
rgit -C "$real/origin.git" config uploadpack.allowFilter true
rgit init -q "$real/build"
for n in 1 2 3; do
  printf '%s\n' "$n" > "$real/build/main.txt"
  rgit -C "$real/build" add main.txt
  rgit -C "$real/build" commit -qm "main $n"
done
main_then=$(rgit -C "$real/build" rev-parse HEAD)
# The previous release: main's first commit under a release tag, which the leg's history step
# fetches with main's history and the release tags.
release=$(rgit -C "$real/build" rev-parse "$main_then~2")
rgit -C "$real/build" tag legion-envoy-v1.0.0 "$release"
rgit -C "$real/build" checkout -q -b side HEAD~1
printf 'side\n' > "$real/build/side.txt"
rgit -C "$real/build" add side.txt
rgit -C "$real/build" commit -qm "a commit under no group's head"
side=$(rgit -C "$real/build" rev-parse HEAD)
rgit -C "$real/build" checkout -q --detach "$main_then"
printf '4\n' > "$real/build/main.txt"
rgit -C "$real/build" commit -qam "main 4, under no group's head"
newer=$(rgit -C "$real/build" rev-parse HEAD)
rgit -C "$real/build" checkout -q --detach "$main_then"
printf 'ahead\n' > "$real/build/group.txt"
rgit -C "$real/build" add group.txt
rgit -C "$real/build" commit -qm "the group ahead's entry (#9763)"
ahead=$(rgit -C "$real/build" rev-parse HEAD)
printf 'this\n' > "$real/build/group.txt"
rgit -C "$real/build" commit -qam "this group's entry (#9758)"
group_head=$(rgit -C "$real/build" rev-parse HEAD)
group_ref=refs/heads/gh-readonly-queue/main/pr-9758-$ahead
rgit -C "$real/build" push -q "$real/origin.git" "$main_then:refs/heads/main" "$side:refs/heads/side" \
  "$group_head:$group_ref" refs/tags/legion-envoy-v1.0.0

# The stand-ins the history step runs beside git: its own pkill and pgrep, after a fetch that does
# not complete, would kill every git process of the machine the harness runs on, as
# fetch-main-history.test.sh says, so each records its arguments instead and finds no process.
real_stubs=$real/stubs
mkdir -p "$real_stubs"
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\necho "%s $*" >> "%s/calls"\nexit 1\n' "$tool" "$real_stubs" > "$real_stubs/$tool"
  chmod +x "$real_stubs/$tool"
done

# real_checkout [history]: a fresh checkout of the group's head, one commit deep, with ci-leg.sh
# and the scripts it runs beside it, and, given history, the leg's history step run in it, which
# points origin/main at main's tip of that moment; prints its directory.
real_checkout() {
  local dir
  dir=$(mktemp -d "$real/checkout.XXXXXX")
  rgit init -q "$dir"
  rgit -C "$dir" remote add origin "file://$real/origin.git"
  rgit -C "$dir" fetch -q --depth=1 --no-tags origin "$group_ref"
  rgit -C "$dir" checkout -q --detach FETCH_HEAD
  mkdir -p "$dir/.github/scripts"
  cp "$script_dir/ci-leg.sh" "$script_dir/leg-evidence.sh" "$script_dir/leg-failed-targets.sh" \
    "$script_dir/base-tool.sh" "$script_dir/fetch-main-history.sh" "$dir/.github/scripts/"
  if [ "${1:-}" = history ]; then
    (cd "$dir" && PATH="$real_stubs:$PATH" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
      .github/scripts/fetch-main-history.sh) > /dev/null
  fi
  echo "$dir"
}

# real_stored <checkout> <sha>: true when the checkout's own object store holds the object. The
# history step makes the checkout a partial clone of origin, where a read such as `git cat-file -e`
# fetches from origin any object it lacks, so the list of the store's objects is read instead, whole
# before it is searched. A list git could not make answers neither true nor false.
real_stored() {
  local objects
  objects=$(rgit -C "$1" cat-file --batch-all-objects --batch-check='%(objectname)' 2> /dev/null) || {
    echo unreadable
    return
  }
  grep -qxF -- "$2" <<< "$objects" && echo true || echo false
}

# real_validate <checkout> <base> [<previous release>]: ci-leg.sh validate for test-arm64 leg 1 of
# the group's merge group run, base.txt holding <base> and previous-release.txt <previous release>
# (the release unless given), with the real git; stdout in $out, stderr in $err, exit status in
# $status.
real_validate() {
  local dir=$1
  temp=$(mktemp -d "$real/temp.XXXXXX")
  mkdir -p "$temp/ci-targets/parts"
  jq -n --arg head "$group_head" '{run_id: "4711", run_attempt: "1", head_sha: $head, route: "group", complete: true,
    legs: {"test-arm64": {"1": {labels: ["//:pass_test"], bun_checkout: false, playwright: false, dispatch_host: false,
      machine_watch: false, dispatch_build_cache: false, docker: false, env_inherit: [], daily: [],
      step_minutes: 30}}}}' \
    > "$temp/ci-targets/selection.json"
  printf '//:pass_test\n' > "$temp/ci-targets/parts/test-arm64-1.txt"
  printf '%s\n' "$2" > "$temp/ci-targets/base.txt"
  printf '%s\n' "${3:-$release}" > "$temp/ci-targets/previous-release.txt"
  status=0
  out=$(GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 RUNNER_TEMP="$temp" GITHUB_RUN_ID=4711 \
    GITHUB_RUN_ATTEMPT=1 GITHUB_SHA="$group_head" GITHUB_EVENT_NAME=merge_group GITHUB_REF="$group_ref" \
    GITHUB_ACTIONS=true timeout 120 bash "$dir/.github/scripts/ci-leg.sh" validate test-arm64 1 2> "$work/err") ||
    status=$?
  err=$(< "$work/err")
}

# The group ahead merges between targets and this leg, as in the run: main moves onto its head
# before the leg's checkout, so the leg's history step fetches that newer main, and validate must
# hold base.txt's older commit all the same.
echo "case: a merge group whose group ahead merged after targets ran holds targets' base (run 49732616412)"
rgit -C "$real/build" push -q -f "$real/origin.git" "$ahead:refs/heads/main"
dir=$(real_checkout history)
check "the control holds: the leg's history step fetched main at the group ahead's head, which is under this group's head" \
  "$(is "$(rgit -C "$dir" rev-parse refs/remotes/origin/main):$(rgit -C "$real/build" rev-parse "$group_head^")" "$ahead:$ahead")"
check "the control holds: the history step fetched the release tag" \
  "$(is "$(rgit -C "$dir" rev-parse refs/tags/legion-envoy-v1.0.0)" "$release")"
real_validate "$dir" "$main_then"
check "validate exits 0" "$(is "$status" 0)"
check "origin/main is base.txt's commit, not main's tip" \
  "$(is "$(rgit -C "$dir" rev-parse refs/remotes/origin/main)" "$main_then")"
check "the first-parent range from the base to the head is whole: both entries" \
  "$(is "$(rgit -C "$dir" rev-list --first-parent "$group_head" "^$main_then" | tr '\n' ' ')" "$group_head $ahead ")"
check "and the checkout is not shallow" "$(is "$(rgit -C "$dir" rev-parse --is-shallow-repository)" false)"
rgit -C "$real/build" push -q -f "$real/origin.git" "$main_then:refs/heads/main"

# Origin holds the side commit, on a branch the history step does not fetch, so the checkout is a
# partial clone that lacks a commit its origin can serve: validate must refuse it as missing, not
# fetch it and then judge its ancestry.
echo "case: a base.txt commit the checkout lacks, which origin holds, is refused as missing and is not fetched"
dir=$(real_checkout history)
check "the control holds: the checkout lacks the side commit" "$(is "$(real_stored "$dir" "$side")" false)"
real_validate "$dir" "$side"
check "validate exits 1" "$(is "$status" 1)"
check "names the commit the checkout does not hold" \
  "$(contains "$err" "the checkout holds no commit $side, the change base the targets job's base.txt names")"
check "fetches nothing: the checkout still lacks the side commit" "$(is "$(real_stored "$dir" "$side")" false)"
check "origin/main is not moved: it is still main's tip, as the history step fetched it" \
  "$(is "$(rgit -C "$dir" rev-parse refs/remotes/origin/main)" "$main_then")"

echo "case: a previous-release.txt commit the checkout lacks, which origin holds, is refused as missing and is not fetched"
dir=$(real_checkout history)
check "the control holds: the checkout holds the release and lacks the side commit" \
  "$(is "$(real_stored "$dir" "$release") $(real_stored "$dir" "$side")" "true false")"
real_validate "$dir" "$main_then" "$side"
check "validate exits 1" "$(is "$status" 1)"
check "names the commit and the file" \
  "$(contains "$err" "the checkout holds no commit $side, the previous release $temp/ci-targets/previous-release.txt names")"
check "fetches nothing: the checkout still lacks the side commit" "$(is "$(real_stored "$dir" "$side")" false)"

echo "case: a base.txt commit the checkout holds that is no ancestor of the group's head fails validate"
rgit -C "$real/build" push -q -f "$real/origin.git" "$newer:refs/heads/main"
dir=$(real_checkout history)
check "the control holds: the history step fetched main's newer commit" "$(is "$(real_stored "$dir" "$newer")" true)"
real_validate "$dir" "$newer"
check "validate exits 1" "$(is "$status" 1)"
check "names the base and the head" \
  "$(contains "$err" "the change base $newer, which the targets job's base.txt names, is no ancestor of $group_head, the commit this leg tests")"
check "origin/main is not moved" "$(is "$(rgit -C "$dir" rev-parse refs/remotes/origin/main)" "$newer")"
rgit -C "$real/build" push -q -f "$real/origin.git" "$main_then:refs/heads/main"

echo "case: a leg whose history step did not run fails validate, and fetches nothing to make up for it"
dir=$(real_checkout)
real_validate "$dir" "$main_then"
check "validate exits 1" "$(is "$status" 1)"
check "names the shallow checkout and the step" "$(contains "$err" "this checkout is shallow (git rev-parse --is-shallow-repository printed \"true\")")"
check "the checkout is still one commit deep" "$(is "$(rgit -C "$dir" rev-list --count HEAD)" 1)"
check "origin/main is not set" "$(is "$(rgit -C "$dir" rev-parse -q --verify refs/remotes/origin/main || echo unset)" unset)"
check "no history step called pkill or pgrep: every fetch completed" \
  "$(is "$(cat "$real_stubs/calls" 2> /dev/null || echo none)" none)"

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
check "reads no target verdict" "$(is "$(count "$calls" "verdict --command test --requested")" 0)"

# --------------------------------------------------------------------------------- the service

new_case "the service step writes runtime.bazelrc once, with every identity, and freezes it"
select_leg test-arm64 1 '["//:pass_test"]'
mkdir -p "$temp/runtime.bazelrc.d"
printf 'test:ci --test_env=LEGION_ID_ARCHIVE=v1:sha256:abc\n\n' > "$temp/runtime.bazelrc.d/ids.bazelrc"
leg service test-arm64 1
rc="$temp/runtime.bazelrc"
check "exits 0" "$(is "$status" 0)"
check "runs runtime-inputs over no job service and no container, a host leg's, into the file" \
  "$(has "$calls" "run --config=ci //tools/bazelci/cmd/runtime-inputs -- services --images-json {} --settings-json {} --bazelrc $rc")"
check "starts no container of its own" "$(is "$docker_calls" "")"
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
check "the job's services are no input: runtime-inputs reads no --services-json" \
  "$(is "$(count "$calls" "--services-json")" 0)"

# A test-browser leg whose entry says playwright takes its two service identities from
# `runtime-inputs browser`, run from the checkout's root with the container's image and options,
# so the browser bytes enter the shards' keys; other legs take `runtime-inputs services`.
browser_image=ghcr.io/cybermonklabs/legion/ci@sha256:$(printf '%064d' 9)
browser_options='--user 1001 --ipc=host'
browser_rc="test:ci --test_env=LEGION_SERVICE_IMAGES=v1:sha256:$(printf '%064d' 3)
test:ci --test_env=LEGION_SERVICE_SETTINGS=v1:sha256:$(printf '%064d' 4)"
new_case "a Playwright browser leg freezes its browser identities"
select_leg test-browser 1 '["//packages/dispatch:e2e_full_shard_1"]' '[]' \
  '.route = "group" | .legs["test-browser"]["1"].playwright = true'
export BROWSER_IMAGE=$browser_image BROWSER_CONTAINER_OPTIONS=$browser_options
leg service test-browser 1
check "exits 0" "$(is "$status" 0)"
check "runs the built runtime-inputs from the checkout's root, with the container's image and options" \
  "$(has "$calls" "runtime-inputs browser in $root BROWSER_IMAGE=$browser_image BROWSER_CONTAINER_OPTIONS=$browser_options")"
check "builds it rather than running it under bazel run, whose directory is its runfiles" \
  "$(has "$calls" "build --config=ci //tools/bazelci/cmd/runtime-inputs")"
check "the frozen runtime.bazelrc holds the browser identities and nothing else" "$(is "$(cat "$temp/runtime.bazelrc")" "$browser_rc")"
check "runs no runtime-inputs services" "$(is "$(count "$calls" "runtime-inputs -- services")" 0)"
check "is read-only and recorded" \
  "$(is "$(stat -c %a "$temp/runtime.bazelrc") $(test -s "$temp/leg/runtime.bazelrc.sha256" && echo recorded)" "444 recorded")"

new_case "a non-browser leg's runtime.bazelrc holds the services' identities, never the browser's"
select_leg test-x86_64 1 '["//packages/dispatch:e2e_host_test"]' '[]' '.legs["test-x86_64"]["1"].playwright = true'
export BROWSER_IMAGE=$browser_image BROWSER_CONTAINER_OPTIONS=$browser_options
leg service test-x86_64 1
check "exits 0" "$(is "$status" 0)"
check "runs no runtime-inputs browser" "$(is "$(count "$calls" "runtime-inputs browser")" 0)"
check "holds the services' identities" "$(is "$(cat "$temp/runtime.bazelrc")" "test:ci --test_env=LEGION_SERVICE_IMAGES=v1:sha256:$(printf '%064d' 1)
test:ci --test_env=LEGION_SERVICE_SETTINGS=v1:sha256:$(printf '%064d' 2)")"
check "passes no container: a host leg runs in none, whatever BROWSER_IMAGE says" \
  "$(has "$calls" "run --config=ci //tools/bazelci/cmd/runtime-inputs -- services --images-json {} --settings-json {} --bazelrc $temp/runtime.bazelrc")"

new_case "a browser leg with no Playwright target identifies its container's image and options"
select_leg test-browser 1 '["//:pass_test"]'
export BROWSER_IMAGE=$browser_image BROWSER_CONTAINER_OPTIONS=$browser_options
leg service test-browser 1
check "exits 0" "$(is "$status" 0)"
check "runs no runtime-inputs browser" "$(is "$(count "$calls" "runtime-inputs browser")" 0)"
check "passes the image and the options as the container service's inputs" \
  "$(has "$calls" "run --config=ci //tools/bazelci/cmd/runtime-inputs -- services --images-json {\"container\":\"$browser_image\"} --settings-json {\"container\":{\"options\":\"$browser_options\"}} --bazelrc $temp/runtime.bazelrc")"

new_case "a browser leg without its container's image fails by name"
select_leg test-browser 1 '["//:pass_test"]'
leg service test-browser 1
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "BROWSER_IMAGE is unset: every test of a test-browser leg runs in the job's container")"
check "writes no runtime.bazelrc" "$(is "$(test -e "$temp/runtime.bazelrc" && echo rc)" "")"

# browser_refused <what> <the reason's text>: the service step of a Playwright browser leg fails,
# writing and recording no runtime.bazelrc.
browser_refused() {
  leg service test-browser 1
  check "$1: exits 1" "$(is "$status" 1)"
  check "$1: names it" "$(contains "$err" "$2")"
  check "$1: writes no runtime.bazelrc and records none" \
    "$(is "$(test -e "$temp/runtime.bazelrc" && echo rc)$(test -e "$temp/leg/runtime.bazelrc.sha256" && echo sha)" "")"
}
for refusal in missing partial failed; do
  new_case "a Playwright browser leg's service step refuses: $refusal"
  select_leg test-browser 1 '["//packages/dispatch:e2e_full_shard_1"]' '[]' '.legs["test-browser"]["1"].playwright = true'
  export BROWSER_IMAGE=$browser_image BROWSER_CONTAINER_OPTIONS=$browser_options
  case $refusal in
    missing)
      export STUB_BROWSER_OUTPUT=''
      browser_refused "no output" "runtime-inputs browser printed \"\", not the two assignments"
      ;;
    partial)
      STUB_BROWSER_OUTPUT="LEGION_SERVICE_IMAGES=v1:sha256:$(printf '%064d' 3)"
      export STUB_BROWSER_OUTPUT
      browser_refused "one assignment" "not the two assignments LEGION_SERVICE_IMAGES=<identity> and LEGION_SERVICE_SETTINGS=<identity>"
      ;;
    failed)
      export STUB_BROWSER_EXIT=1
      browser_refused "a failed run" "runtime-inputs browser failed (its error is above)"
      check "a failed run: keeps the program's own error" "$(contains "$err" "browser runtime input is missing or empty: packages/contracts/dist")"
      ;;
  esac
done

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
refused_line "the fuzz count" "test:ci --test_env=LEGION_RUN_FUZZ_ITERS=2000" "names a variable that reaches its targets from the test step's environment alone"
refused_line "the property count" "test:ci --test_env=LEGION_KEPT_PROPERTY_RUNS=8" "names a variable that reaches its targets from the test step's environment alone"
refused_line "a name set twice" "test:ci --test_env=GOCACHE=/elsewhere" "runtime.bazelrc would set GOCACHE more than once"

# -------------------------------------------------------------------------- the ordinary run

new_case "the ordinary run reads the frozen file, passes the step's variables, and its verdict passes"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json" LEGION_RUN_FUZZ_ITERS=2000 LEGION_KEPT_PROPERTY_RUNS=8
# A fixed reading of the machine, so the diagnostic's format is checked without depending on the
# host's live processes: two of the largest, one with a where-annotation and one without.
printf '%s\n' '1048576 2048 500000 1.50' > "$temp/machine"
printf '%s\t%s\t%s\n' 2097152 compile 'internal/foo in //x:y_test' >> "$temp/machine"
printf '%s\t%s\t%s\n' 1048576 omp '' >> "$temp/machine"
export CI_LEG_MACHINE_SNAPSHOT="$temp/machine"
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "records Bazel's exit status" "$(is "$(cat "$temp/leg/ordinary/status")" 0)"
check "runs bazel test over the part with the frozen file and its BEP in the leg" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc test --config=ci $fast_flags $lost_flags --build_event_json_file=$temp/leg/ordinary/bep.json --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --target_pattern_file=$temp/ci-targets/parts/test-arm64-1.txt")"
check "Bazel's client environment holds the step's fuzz and property values, the change base and the event" \
  "$(has "$calls" "env LEGION_RUN_FUZZ_ITERS=2000 LEGION_KEPT_PROPERTY_RUNS=8 LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=pull_request CI_COMPARISON_KIND=unset")"
check "logs the machine as Bazel starts: memory, swap, disk, load and each of the largest processes with its work" \
  "$(contains "$out" '^ci-leg: machine [0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z: available memory 1048576 kB, swap used 2048 kB, free disk 500000 kB, load 1.50; largest: compile 2048 MB (internal/foo in //x:y_test), omp 1024 MB$')"
check "stops logging it once Bazel has exited" "$(is "$(count "$out" "ci-leg: machine ")" 1)"
leg evidence test-arm64 1 ordinary
check "evidence exits 0" "$(is "$status" 0)"
check "evidence writes the ordinary run's test-results.jsonl" "$(is "$(wc -l < "$temp/leg/ordinary/test-results.jsonl" | tr -d ' ')" 3)"
leg verdict test-arm64 1
check "verdict exits 0" "$(is "$status" 0)"
check "verdict passes it" "$(contains "$out" "PASS, every label of its part PASS and complete")"
check "verdict asks the reader about exactly the part" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc --noblock_for_lock run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test --requested $temp/ci-targets/parts/test-arm64-1.txt --action-logs $temp/leg/ordinary/action-stderr $temp/leg/ordinary/bep.json")"
check "keeps the judgment" "$(is "$(jq -r .outcome "$temp/leg/ordinary/verdict.json")" PASS)"
check "a pull-request run owes no daily pair" "$(is "$(count "$calls" "/fresh/")" 0)"
check "runs the reader built from the tree under test, which builds" \
  "$(has "$calls" "run //tools/bazelci/cmd/bazel-cache in $root")"
check "and makes no worktree of the base" "$(is "$(count "$git_calls" "worktree")" 0)"

# A member that breaks a package the verdict reader depends on (tools/bazelci/bep or execlog) would
# leave the leg no verdict, so no failed-target file, and the bot no cause. Where the reader does
# not build from the tree under test, the leg builds it from the change base and judges with it.
new_case "the verdict of a group whose tree does not build the verdict reader: the reader is built from the base"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
leg evidence test-arm64 1 ordinary
export STUB_UNBUILDABLE=$root
leg verdict test-arm64 1
check "verdict exits 0" "$(is "$status" 0)"
check "verdict passes it" "$(contains "$out" "PASS, every label of its part PASS and complete")"
check "keeps the judgment" "$(is "$(jq -r .outcome "$temp/leg/ordinary/verdict.json" 2> /dev/null)" PASS)"
check "says the reader is built from the base" \
  "$(contains "$out$err" "the verdict reader does not build from the tree under test, so it is built from the change base $base_sha")"
check "builds it in a worktree of base.txt's commit" \
  "$(contains "$git_calls" "^worktree add --quiet --detach $temp/base-tool\.[A-Za-z0-9]*/base $base_sha\$")"
check "runs it there" "$(contains "$calls" "^run //tools/bazelci/cmd/bazel-cache in $temp/base-tool\.[A-Za-z0-9]*/base\$")"
check "asks it about exactly the part" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test --requested $temp/ci-targets/parts/test-arm64-1.txt --action-logs $temp/leg/ordinary/action-stderr $temp/leg/ordinary/bep.json")"
check "then removes the worktree" "$(contains "$git_calls" "^worktree remove --force $temp/base-tool\.[A-Za-z0-9]*/base\$")"

new_case "the ordinary run records the kernel's out-of-memory kill counts before and after Bazel"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
# A machine's /proc/vmstat and a job cgroup's memory.events, each with its oom_kill line. The
# planted kill raises each by 1, as the kernel's killer does when it ends the planted process, and
# exits 137, the SIGKILL that reaches the step through sudo and timeout; the stand-in Bazel raises
# each by 1 again while it runs, as when the kernel kills a compiler.
printf '%s\n' 'pgfault 99' 'oom_kill 3' 'pgmajfault 4' > "$temp/vmstat"
printf '%s\n' 'low 0' 'high 0' 'max 0' 'oom 1' 'oom_kill 0' 'oom_group_kill 0' > "$temp/memory.events"
raise="for counts in $temp/vmstat $temp/memory.events; do awk '\$1 == \"oom_kill\" { \$2 += 1 } { print }' \"\$counts\" > \"\$counts.new\" && mv \"\$counts.new\" \"\$counts\"; done; exit 137"
export CI_LEG_VMSTAT="$temp/vmstat" CI_LEG_MEMORY_EVENTS="$temp/memory.events" STUB_OOM_KILLS=1 CI_LEG_OOM_CONTROL="$raise"
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "logs the planted kill's effect on each count, and the userspace killers' state" \
  "$(contains "$out" "^ci-leg: test-arm64 leg 1: a planted out-of-memory kill moved the counts: machine 3 to 4, job cgroup 0 to 1; a count it did not raise by 1 reads as unread; userspace killers: systemd-oomd [a-z]*, earlyoom [a-z]*$")"
check "records each count before and after the run, and that the planted kill ran" \
  "$(is "$(jq -c . "$temp/leg/ordinary/oom-kills.json")" '{"vmstat":{"before":4,"after":5},"cgroup":{"before":1,"after":2},"control":"ran"}')"
check "logs both counts" \
  "$(contains "$out" "^ci-leg: test-arm64 leg 1: the out-of-memory killer's count while Bazel ran: machine 4 to 5, job cgroup 1 to 2$")"

new_case "a count the planted kill ran and did not raise by 1 reads as unread, since it is blind"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
printf '%s\n' 'pgfault 99' 'oom_kill 3' 'pgmajfault 4' > "$temp/vmstat"
printf '%s\n' 'low 0' 'high 0' 'max 0' 'oom 1' 'oom_kill 0' 'oom_group_kill 0' > "$temp/memory.events"
# The planted kill lands outside the job cgroup, as a systemd scope does: only the machine count sees it.
raise="awk '\$1 == \"oom_kill\" { \$2 += 1 } { print }' $temp/vmstat > $temp/vmstat.new && mv $temp/vmstat.new $temp/vmstat; exit 137"
export CI_LEG_VMSTAT="$temp/vmstat" CI_LEG_MEMORY_EVENTS="$temp/memory.events" STUB_OOM_KILLS=1 CI_LEG_OOM_CONTROL="$raise"
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "records the count the planted kill did not raise as unread before the run" \
  "$(is "$(jq -c . "$temp/leg/ordinary/oom-kills.json")" '{"vmstat":{"before":4,"after":5},"cgroup":{"before":null,"after":1},"control":"ran"}')"
check "logs it as unreadable" \
  "$(contains "$out" "^ci-leg: test-arm64 leg 1: the out-of-memory killer's count while Bazel ran: machine 4 to 5, job cgroup unreadable$")"

new_case "where the planted kill cannot run, as in a job container, the counts are used as read and marked unproven"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
printf '%s\n' 'pgfault 99' 'oom_kill 3' 'pgmajfault 4' > "$temp/vmstat"
printf '%s\n' 'low 0' 'high 0' 'max 0' 'oom 1' 'oom_kill 0' 'oom_group_kill 0' > "$temp/memory.events"
export CI_LEG_VMSTAT="$temp/vmstat" CI_LEG_MEMORY_EVENTS="$temp/memory.events" STUB_OOM_KILLS=1 CI_LEG_OOM_CONTROL='exit 1'
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "logs that the planted kill did not run, and that the counts are unproven" \
  "$(contains "$out" "^ci-leg: test-arm64 leg 1: the planted out-of-memory kill did not run (exit 1), so the counts are used as read, unproven; userspace killers: systemd-oomd [a-z]*, earlyoom [a-z]*$")"
check "records the counts as read, and that the planted kill did not run" \
  "$(is "$(jq -c . "$temp/leg/ordinary/oom-kills.json")" '{"vmstat":{"before":3,"after":4},"cgroup":{"before":0,"after":1},"control":"not_run (exit 1)"}')"

new_case "an out-of-memory count the step cannot read is recorded as unreadable, never as 0"
select_leg test-arm64 1 '["//:pass_test"]'
leg validate test-arm64 1
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
printf '%s\n' 'pgfault 99' > "$temp/vmstat"
export CI_LEG_VMSTAT="$temp/vmstat" CI_LEG_MEMORY_EVENTS="$temp/no-such-memory.events" STUB_OOM_KILLS=1
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "records a count with no oom_kill line, and one in no file, as null" \
  "$(is "$(jq -c '{vmstat, cgroup}' "$temp/leg/ordinary/oom-kills.json")" '{"vmstat":{"before":null,"after":null},"cgroup":{"before":null,"after":null}}')"
check "logs each as unreadable" \
  "$(contains "$out" "^ci-leg: test-arm64 leg 1: the out-of-memory killer's count while Bazel ran: machine unreadable, job cgroup unreadable$")"

new_case "the ordinary run reports predicted and actual test work and wall time"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].predicted_test_seconds = 12.5'
leg service test-arm64 1
jq -c 'if .id.testResult.label == "//:pass_test" then
    .testResult.testAttemptDuration = "2.5s" | .testResult.testAttemptDurationMillis = "8000"
  elif .id.testResult.label == "@@ext+//:ext_test" then
    del(.testResult.testAttemptDuration) | .testResult.testAttemptDurationMillis = "1250"
  elif .id.testResult.label == "//:reports_test" then
    .testResult.cachedLocally = true | .testResult.testAttemptDuration = "99s"
  else . end' "$shapes/cold/bep.json" > "$temp/timing-bep.json"
export STUB_ORDINARY_BEP="$temp/timing-bep.json" STUB_TEST_WORK_JSON='{"seconds":3.75,"complete":true}'
leg ordinary test-arm64 1
check "ordinary exits 0" "$(is "$status" 0)"
check "ordinary runs no verdict reader" "$(is "$(count "$calls" "bazel-cache -- verdict")" 0)"
leg verdict test-arm64 1
check "compares predicted work with actual executed work and names wall time separately" \
  "$(contains "$out" 'predicted test work 12\.5 s; actual executed test work 3\.75 s; ordinary wall [0-9][0-9]* s')"
check "the existing verdict reader runs once" "$(is "$(count "$calls" "bazel-cache -- verdict")" 1)"

new_case "the verdict labels incomplete and missing work evidence"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
jq -c 'select(.id.buildFinished == null and .lastMessage != true)' "$shapes/cold/bep.json" > "$temp/partial-bep.json"
export STUB_ORDINARY_BEP="$temp/partial-bep.json" STUB_TEST_WORK_JSON='{"seconds":1,"complete":false}'
leg ordinary test-arm64 1
leg verdict test-arm64 1
check "partial evidence is labelled" "$(contains "$out" 'actual executed test work [0-9.]* (partial BEP) s; ordinary wall')"
rm -f "$temp/leg/ordinary/bep.json"
leg verdict test-arm64 1
check "missing evidence is unknown" "$(contains "$out" 'actual executed test work unknown s; ordinary wall')"

new_case "a failed ordinary run is recorded and the step succeeds"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
export STUB_ORDINARY_EXIT=3
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "records 3" "$(is "$(cat "$temp/leg/ordinary/status")" 3)"
check "runs Bazel once: a failed ordinary run is never started again" \
  "$(is "$(count "$calls" "--build_event_json_file=$temp/leg/ordinary/bep.json")" 1)"

# Run 50343562266, test-arm64 leg 7: the ordinary run's client lost its server ("Server terminated
# abruptly ... Server sendMessage() failed", exit 37) while the server ran on and kept the command's
# lock, and the verdict step's Bazel waited on that lock ("Another command (pid=19376) is running.
# Waiting for it to complete on the server") from 17:34:33Z until the run was cancelled at
# 20:23:49Z. The ordinary step now ends such a server, so every later step starts a new one and the
# verdict judges the run's BEP.
new_case "the ordinary step ends a server its lost client left holding the lock"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
# The run's BEP names the leg's execution root under the stand-in's output base, as Bazel's
# workspace event names the server's.
jq -c --arg root "$work/output_base/execroot/_main" \
  'if .workspaceInfo then .workspaceInfo.localExecRoot = $root else . end' "$shapes/cold/bep.json" > "$temp/left-bep.json"
export STUB_ORDINARY_BEP="$temp/left-bep.json" STUB_ORDINARY_EXIT=37 STUB_SERVER_LEFT=1 \
  STUB_LOCK_HELD="$temp/lock-holder" STUB_LOCK_WAIT=30
leg ordinary test-arm64 1
left=$(cat "$temp/lock-holder")
check "ordinary records 37" "$(is "$(cat "$temp/leg/ordinary/status")" 37)"
check "the server the lost client left is ended" "$(kill -0 "$left" 2> /dev/null && echo false || echo true)"
check "the step says it ended it" "$(contains "$out" "still ran a command no client waited for; ended that server")"
check "it asked Bazel whether the lock was held, without waiting" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc --noblock_for_lock info --config=ci release")"
leg verdict test-arm64 1
check "the verdict then judges the BEP and passes it" "$(is "$status" 0)"
check "no Bazel call of either step waited for the lock" "$(is "$(count "$calls" "lock-wait ")" 0)"
kill "$left" 2> /dev/null || true

new_case "a left server that leads its own process group is ended with its group"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
jq -c --arg root "$work/output_base/execroot/_main" \
  'if .workspaceInfo then .workspaceInfo.localExecRoot = $root else . end' "$shapes/cold/bep.json" > "$temp/left-bep.json"
export STUB_ORDINARY_BEP="$temp/left-bep.json" STUB_ORDINARY_EXIT=37 STUB_SERVER_LEFT=1 STUB_SERVER_GROUP=1 \
  STUB_LOCK_HELD="$temp/lock-holder" STUB_LOCK_WAIT=30
leg ordinary test-arm64 1
left=$(cat "$temp/lock-holder")
child=$(cat "$work/output_base/server/child.pid")
check "the stand-in's other process is in the server's own group" "$(is "$(cat "$work/output_base/server/child.pgid")" "$left")"
check "the server is ended" "$(kill -0 "$left" 2> /dev/null && echo false || echo true)"
check "and the other process of its group with it" "$(kill -0 "$child" 2> /dev/null && echo false || echo true)"
kill -KILL -- "-$left" 2> /dev/null || true
rm -f "$work/output_base/server/server.pid.txt" "$work/output_base/server/child.pid" "$work/output_base/server/child.pgid"

new_case "a failed ordinary run whose server is free leaves the server running"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
(exec -a "bazel(stand-in server) --output_base=$work/output_base" sleep 300) < /dev/null > /dev/null 2>&1 &
free=$!
mkdir -p "$work/output_base/server"
echo "$free" > "$work/output_base/server/server.pid.txt"
# The BEP names the stand-in's output base, as the left-server case's does, so the only thing
# that keeps this server running is the probe's answer that its lock is free.
jq -c --arg root "$work/output_base/execroot/_main" \
  'if .workspaceInfo then .workspaceInfo.localExecRoot = $root else . end' "$shapes/cold/bep.json" > "$temp/free-bep.json"
export STUB_ORDINARY_BEP="$temp/free-bep.json" STUB_ORDINARY_EXIT=3
leg ordinary test-arm64 1
check "ordinary records 3" "$(is "$(cat "$temp/leg/ordinary/status")" 3)"
check "a server whose lock is free is not ended" "$(kill -0 "$free" 2> /dev/null && echo true || echo false)"
check "the step ends no server" "$(is "$(count "$out" "ended that server")" 0)"
kill "$free" 2> /dev/null || true
rm -f "$work/output_base/server/server.pid.txt"

# A lock still held when the verdict runs, as by a client that outlived its step: nothing else in
# the verdict step runs Bazel, so the verdict asks Bazel not to wait (--noblock_for_lock) and fails
# the leg at once, naming it.
new_case "a lock still held at the verdict fails it at once"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
(exec -a "bazel client still running" sleep 300) < /dev/null > /dev/null 2>&1 &
echo "$!" > "$temp/lock-holder"
export STUB_LOCK_HELD="$temp/lock-holder" STUB_LOCK_WAIT=30
leg verdict test-arm64 1
check "verdict fails" "$(is "$status" 1)"
check "no Bazel call waited for the lock" "$(is "$(count "$calls" "lock-wait ")" 0)"
check "names the command the server still runs" \
  "$(contains "$err" "the verdict reader did not run: the leg's Bazel server still runs another command")"
check "the verdict asks Bazel not to wait for the lock" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc --noblock_for_lock build --config=ci //tools/bazelci/cmd/bazel-cache")"
check "the verdict does not build a fallback reader for a held lock" "$(is "$(count "$git_calls" "worktree")" 0)"
kill "$(cat "$temp/lock-holder")" 2> /dev/null || true

# --------------------------------------- the ordinary step cut at the leg's deadline or its limit

# The ordinary step's `run:` text, read from the real ci.yaml, with the leg's number in place of its
# matrix expression: the file GitHub's runner writes and runs as `bash -e <file>` on a host leg (a
# step with no `shell:`, as the leg's log shows; `sh -e <file>` in a job container, which runs the
# one `exec` alike). At the step's timeout-minutes, and on the run's cancel, a host
# leg's runner sends that one shell SIGINT, then SIGTERM 7.5 s later, then kills that shell alone
# 2.5 s after that, and never signals its process group; in a job container it signals only the
# host's docker exec client, so the step's own deadline is what stops it there.
ci_yaml="$script_dir/../workflows/ci.yaml"
step_text=$(python3 - "$ci_yaml" <<'PY'
import sys
import yaml

with open(sys.argv[1], encoding="utf-8") as workflow:
    steps = yaml.safe_load(workflow)["jobs"]["test-arm64"]["steps"]
command, = (step["run"] for step in steps if step.get("name") == "Run this leg's ordinary bazel test")
print(command, end="")
PY
)
step_text=${step_text//'${{ matrix.leg }}'/1}

# marked: the PIDs of every process whose environment holds this case's CI_LEG_TEST_MARK, one a
# line: each process the step started inherits it, so one left behind is found wherever it went.
marked() {
  local file pid
  for file in $(grep -lsxzF -- "CI_LEG_TEST_MARK=$mark" /proc/[0-9]*/environ 2> /dev/null || true); do
    pid=${file#/proc/}
    echo "${pid%/environ}"
  done
}

# run_step <checkout> <step text> <how>: runs the step text in the checkout as the runner does,
# with the case's stand-in settings, and acts on it by <how>:
#   plain     nothing; the stand-in runs as it does by default;
#   runner    the stalling stand-in; SIGINT once it runs, SIGTERM 7.5 s later, and the runner's
#             kill of the step's shell 2.5 s after that. The first gap is 7.5 s times $gap (the
#             runner's own at gap=1; shorter under the harness, since the step forwards each
#             signal as it arrives and the stand-in needs only to be running); the runner's 2.5 s
#             before its kill stays, so the step has that long to end after the last signal;
#   deadline  the stalling stand-in, and no signal from outside: the step's own deadline alone;
#   cap       the stalling stand-in; once it logs the deadline's SIGINT, SIGINT, then, only once it
#             logs that as its second, SIGTERM: three events, of which the step may forward two.
#             Without that acknowledgement by `ends_by` no SIGTERM goes, and the case fails. With
#             $STUB_HOLD the stand-in stays until the harness releases it, just after the SIGTERM
#             goes, so the step cannot end, and miss the SIGTERM, before then.
# A case's `ends_by` is how many seconds after the step's launch it may take to end (25 by
# default), and its `deadline_at`, where it holds the step to ci-leg.sh's deadline, is where that
# deadline falls. In such a case the poll for the stand-in's start runs to 90 s and the poll for
# its first SIGINT to 120 s after the launch, the step's length; the end-wait is `ends_by`, or
# 30 s after a probe. The end-wait runs from the launch, not from the stand-in's first sign of
# life, so a fast runner, whose ci-leg.sh setup takes about a second, waits the same wall time as a
# loaded one, whose setup takes 10 to 15 s. Each event is at least 2 s from the bound its checks
# hold it to.
# In a case with `deadline_at`, a deadline whose SIGINT has not reached the stand-in 10 s after the
# deadline, or after the stand-in started where that is later, is probed with one SIGINT from
# outside ($probed): the stand-in cancels on it (released from any hold first), the run ends, and
# ci-leg.sh's status names the events in the order its trap took them, which deadline_step reads
# with the stand-in's start time. A probed run gets none of <how>'s signals.
# Every `kill -INT` the step's shells run is recorded with its target, by a `kill` function that
# BASH_ENV defines in each of them and that then runs the builtin: $forwards counts those whose
# target is the stand-in, so a forward is counted whether or not the client still runs to log it.
# Then it reads which processes the step started are left before it kills them one by one. It
# sets $status (the step's exit, or `running`), $ready (yes where the stalling stand-in wrote its
# pid), $started_after and $sigint_after (the seconds from the launch to the stand-in's start and
# to its first SIGINT before any probe, from the times the stand-in itself wrote, `ready_at` and
# `sigint_at`, or, where one is missing, from when the harness saw that event), $probed (yes where
# it sent the probe; ended where the step ended before its Bazel wrote its pid), $forwards, $outlasted
# (in a case with `deadline_at`, why the run shows nothing of the deadline: here, a stand-in that
# never started while the step still ran; deadline_step sets it too), $signals (what the stand-in
# logged), $seen (1 when the marker is found on the running stand-in; a plain step can end before
# any read, so the stall cases show the scan sees the step's processes) and $left.
run_step() {
  local at=$1 how=$3 shell pid stall='' gap=${CI_LEG_TEST_GAP_SECONDS:-0.4} launched end_by ready_by
  local want_by
  mark=$RANDOM$RANDOM$RANDOM seen=0 outlasted='' started_after='' sigint_after='' probed='' ready=''
  forwards=''
  printf '%s\n' "$2" > "$temp/step.sh"
  # The recorder: bash reads BASH_ENV as each non-interactive shell starts, and a function shadows
  # the builtin of its name, so ci-leg.sh's forward_cut runs this kill, unchanged.
  printf '%s\n' 'kill() { [ "${1:-}" != -INT ] || printf "%s\n" "${2:-}" >> "${CI_LEG_TEST_KILLS:-/dev/null}"; builtin kill "$@"; }' \
    > "$temp/kill-recorder.sh"
  rm -rf "$temp/stall"
  mkdir -p "$temp/stall"
  [ "$how" = plain ] || stall=$temp/stall
  # A background command of this harness would start with SIGINT and SIGQUIT ignored; the runner
  # starts a step with both at their defaults, so env restores them. The launch's time, on the
  # clock the stand-in writes its start and first SIGINT with, so a late read of either does not
  # move it.
  launch_t=$EPOCHREALTIME
  (cd "$at" && exec env --default-signal=INT,QUIT -u ENVOY_SMOKE_IMAGE -u ENVOY_SMOKE_HELD_PORT_IMAGE \
    -u LEGION_ENVOY_STACK_BIN RUNNER_TEMP="$temp" GITHUB_RUN_ID=4711 GITHUB_RUN_ATTEMPT=2 GITHUB_SHA="$head_sha" \
    GITHUB_EVENT_NAME="$event" GITHUB_REF="$ref" GITHUB_ACTIONS="$actions" GITHUB_JOB=test-arm64 PATH="$work/bin:$PATH" \
    STUB_LOG="$temp/bazel.log" STUB_DOCKER_LOG="$temp/docker.log" STUB_GIT_LOG="$temp/git.log" STUB_GO_LOG="$temp/go.log" \
    STUB_SCRIPT_LOG="$temp/scripts.log" STUB_VERDICTS="$work/verdicts" STUB_READER="$reader" STUB_EXECROOT="$work/execroot" \
    STUB_ORDINARY_STALL="$stall" CI_LEG_MACHINE_SECONDS=1 CI_LEG_TEST_MARK="$mark" \
    BASH_ENV="$temp/kill-recorder.sh" CI_LEG_TEST_KILLS="$temp/stall/kills" \
    bash -e "$temp/step.sh") > "$work/out" 2> "$work/err" &
  shell=$!
  launched=$SECONDS
  end_by=$((launched + ${ends_by:-25}))
  ready_by=$((launched + 90))
  if [ -n "${deadline_at:-}" ]; then
    [ "$end_by" -le $((launched + 120)) ] || end_by=$((launched + 120))
  fi
  if [ "$how" != plain ]; then
    until [ -s "$temp/stall/pid" ] || [ "$SECONDS" -ge "$ready_by" ] || ! kill -0 "$shell" 2> /dev/null; do
      sleep 0.1
    done
    started_after=$((SECONDS - launched))
    [ ! -s "$temp/stall/pid" ] || ready=yes
    [ ! -s "$temp/stall/ready_at" ] || started_after=$(since_launch "$(< "$temp/stall/ready_at")")
    # CI_LEG_TEST_OBSERVER_DELAY: a fault for the harness's own controls, a reader slow by that
    # many seconds after it sees the stand-in start.
    sleep "${CI_LEG_TEST_OBSERVER_DELAY:-0}"
    # One file, not a scan of /proc: the marker on the stand-in shows the scan can see the step.
    seen=$({ grep -lsxzF -- "CI_LEG_TEST_MARK=$mark" "/proc/$(cat "$temp/stall/pid" 2> /dev/null || true)/environ" || true; } | wc -l | tr -d ' ')
    if [ -n "${deadline_at:-}" ] && [ -z "$ready" ] && kill -0 "$shell" 2> /dev/null; then
      outlasted="the stand-in Bazel never started: no pid file $started_after s after the step, which still runs"
    elif [ -n "${deadline_at:-}" ] && [ -z "$ready" ]; then
      # The step ended before its Bazel wrote its pid: a deadline whose SIGINT reached the client
      # after its exec but before its trap kills it so. ci-leg.sh's status says whether that was the
      # deadline (deadline_step reads it), as for a probed run; $started_after bounds the setup.
      probed=ended
    elif [ -n "${deadline_at:-}" ]; then
      # A deadline that fires before the client's subshell reaches its exec sends SIGINT to a bash
      # that ignores it, so the forward is counted and lost; one that never fires sends nothing.
      # Either way no SIGINT reaches the stand-in, and the probe says which it was.
      want_by=$((launched + 10 + (started_after > deadline_at ? started_after : deadline_at)))
      [ "$want_by" -le $((launched + 120)) ] || want_by=$((launched + 120))
      until grep -qx 'SIGINT 1' "$temp/stall/signals" 2> /dev/null || [ "$SECONDS" -ge "$want_by" ]; do
        sleep 0.1
      done
      if grep -qx 'SIGINT 1' "$temp/stall/signals" 2> /dev/null; then
        sigint_after=$((SECONDS - launched))
        [ ! -s "$temp/stall/sigint_at" ] || sigint_after=$(since_launch "$(< "$temp/stall/sigint_at")")
      else
        # Released first: a held stand-in cancels on the probe but cannot end, and ci-leg.sh writes
        # its status only after its client ends.
        [ -z "${STUB_HOLD:-}" ] || touch "$STUB_HOLD"
        kill -INT "$shell" 2> /dev/null || true
        probed=yes
        # The probed run is given 30 s to end and write ci-leg.sh's status.
        end_by=$((SECONDS + 30))
      fi
    fi
  fi
  [ -n "$probed$outlasted" ] || case "$how" in
    runner)
      kill -INT "$shell" 2> /dev/null || true
      sleep "$(awk -v gap="$gap" 'BEGIN { print 7.5 * gap }')"
      kill -TERM "$shell" 2> /dev/null || true
      sleep 2.5
      kill -KILL "$shell" 2> /dev/null || true
      ;;
    cap)
      # The deadline's SIGINT has reached the stand-in (above). The runner's SIGINT, and its SIGTERM
      # only once the stand-in has logged that SIGINT as its second, so the two cannot arrive
      # together. A held stand-in is released just after the SIGTERM goes: the step cannot have
      # ended before it, so its trap takes it, and the recorder counts a third forward whenever the
      # trap makes it, before or after the client ends. With no second SIGINT by `ends_by`, no
      # SIGTERM goes and the stand-in is released, so the failed run ends and writes its status.
      kill -INT "$shell" 2> /dev/null || true
      until grep -qx 'SIGINT 2' "$temp/stall/signals" 2> /dev/null || [ "$SECONDS" -ge "$end_by" ]; do
        sleep 0.1
      done
      if grep -qx 'SIGINT 2' "$temp/stall/signals" 2> /dev/null; then
        kill -TERM "$shell" 2> /dev/null || true
      fi
      [ -z "${STUB_HOLD:-}" ] || touch "$STUB_HOLD"
      ;;
  esac
  while kill -0 "$shell" 2> /dev/null && [ "$SECONDS" -lt "$end_by" ]; do
    sleep 0.1
  done
  if kill -0 "$shell" 2> /dev/null; then
    status=running
  else
    status=0
    wait "$shell" || status=$?
  fi
  # A process of the step that is still ending is given 30 s to go, which a clean run never spends,
  # since the poll ends as soon as the scan is empty: on an overloaded box an ending process took
  # longer than 5 s. A case that expects leftovers sets `leftovers_by` to 1, since the controls'
  # are there for a minute or more. The bound is time, not scans: one scan of /proc takes seconds on
  # a machine of many processes.
  local gone_by=$((SECONDS + ${leftovers_by:-30}))
  until [ -z "$(marked)" ] || [ "$SECONDS" -ge "$gone_by" ]; do
    sleep 0.1
  done
  left=$(marked | paste -sd ' ' -)
  for pid in $left; do kill -KILL "$pid" 2> /dev/null || true; done
  [ "$status" != running ] || wait "$shell" 2> /dev/null || true
  signals=$(cat "$temp/stall/signals" 2> /dev/null || true)
  pid=$(cat "$temp/stall/pid" 2> /dev/null || true)
  forwards=$( { [ -z "$pid" ] || grep -cx -- "$pid" "$temp/stall/kills" 2> /dev/null; } || true)
  forwards=${forwards:-0}
  out=$(< "$work/out")
  err=$(< "$work/err")
}

# since_launch <EPOCHREALTIME>: the whole seconds from run_step's launch ($launch_t) to that time,
# rounded down. EPOCHREALTIME writes the locale's decimal point; a comma is read as a point.
since_launch() {
  awk -v a="${1/,/.}" -v b="${launch_t/,/.}" 'BEGIN { printf "%d\n", a - b }'
}

# deadline_step <checkout> <step text> <how>: run_step for a case that holds the step to ci-leg.sh's
# deadline, `deadline_at` s after the launch on its 2-minute step (the case's
# CI_LEG_DEADLINE_MARGIN_SECONDS before the step's limit). The case's checks are about what that
# deadline does to a running Bazel, so a run where it could not reach one tests none of them. Such
# a run is one whose Bazel started at or after the deadline: a probed run (run_step) whose status
# names the deadline as its first event, or a run whose deadline's SIGINT still reached Bazel as
# its setup ended; and, with `deadline_room`, a run whose deadline reached Bazel fewer than that
# many seconds after the stand-in started, too close for the case's wall-time bounds. It is run
# again, with the deadline at the case's own `deadline_at` plus the setup the harness measured on
# it ($started_after), `ends_by` later by as much and the margin less by as much, so the next run's
# Bazel has about as long before its deadline as the case means where its setup takes no longer.
# Before it does, the processes of the run before must be gone, and the run's leg/ordinary and
# Bazel log are cleared, so nothing of it can count for the next. A run whose deadline was wrong is
# never run again, so the checks judge it: a SIGINT that reached Bazel more than 1 s before the
# deadline (a timer that fires early), a probed run whose status names no deadline first (one that
# never fired), and a probed run whose Bazel had started before the deadline (one whose SIGINT was
# not forwarded). It stops after 3 runs, or where the deadline would pass 100 s of the 120 s step.
# Where the checks cannot hold, it prints $outlasted, the reason, once. $deadline_used is the
# deadline of the run the checks read.
deadline_step() {
  local runs=1 orig_at=$deadline_at orig_by=${ends_by:-25} room=${deadline_room:-0} at by why
  at=$orig_at by=$orig_by
  while :; do
    deadline_at=$at ends_by=$by run_step "$@"
    deadline_used=$at
    [ -z "$outlasted" ] || { echo "  $outlasted"; break; }
    why=''
    if [ -n "$sigint_after" ] && [ $((sigint_after + 1)) -lt "$at" ]; then
      outlasted="the deadline's SIGINT reached Bazel $sigint_after s after the launch, before its $at s deadline"
      echo "  $outlasted"
      break
    elif [ "$probed" = yes ] && [ $((started_after + 1)) -lt "$at" ]; then
      outlasted="no deadline SIGINT reached Bazel, which started $started_after s after the launch, before its $at s deadline; status \"$(cat "$temp/leg/ordinary/status" 2> /dev/null || echo none)\""
      echo "  $outlasted"
      break
    elif [ -n "$probed" ]; then
      if ! grep -q "^[0-9]* cut: the leg's deadline, " "$temp/leg/ordinary/status" 2> /dev/null; then
        outlasted="the deadline's SIGINT never reached a running Bazel ($([ "$probed" = ended ] && echo "the step ended $started_after s after the launch, before its Bazel wrote its pid" || echo "the stand-in had none 10 s after the $at s deadline")), and the step's status, \"$(cat "$temp/leg/ordinary/status" 2> /dev/null || echo none)\", names no deadline first"
        echo "  $outlasted"
        break
      fi
      why="ci-leg.sh's setup outlasted the deadline (an overloaded box): its Bazel started $started_after s after the step, and the deadline is $at s"
    elif [ "$started_after" -ge "$at" ]; then
      # The deadline fired as the setup ended and its SIGINT still reached Bazel: no time to judge.
      why="ci-leg.sh's setup ran $((started_after - at)) s past the $at s deadline (an overloaded box): its Bazel started $started_after s after the step"
    elif [ $((at - started_after)) -lt "$room" ]; then
      # Too little room makes the wall-time floor unusable, but not a late cut: a SIGINT past the
      # deadline's 10 s, or a wall time past its ceiling, is judged here.
      wall=$(cat "$temp/leg/ordinary/wall-seconds" 2> /dev/null || echo 0)
      if [ "${sigint_after:-0}" -gt $((at + 10)) ] || [ "$wall" -gt $((at - started_after + 6)) ] 2> /dev/null; then
        outlasted="the deadline landed late: its SIGINT reached Bazel ${sigint_after:-?} s after the launch, and the wall time is $wall s, against the $at s deadline and a $started_after s setup"
        echo "  $outlasted"
        break
      fi
      why="ci-leg.sh's setup ended $((at - started_after)) s before the $at s deadline, under the $room s the case's wall-time bounds need"
    fi
    [ -n "$why" ] || break
    if [ "$runs" -ge 3 ] || [ $((orig_at + started_after)) -gt 100 ]; then
      outlasted=$why
      echo "  $outlasted"
      break
    fi
    local gone_by=$((SECONDS + 30))
    until [ -z "$(marked)" ] || [ "$SECONDS" -ge "$gone_by" ]; do
      sleep 0.1
    done
    if [ -n "$(marked)" ]; then
      outlasted="processes of run $runs outlived it, so no run after it could be judged alone: $(marked | paste -sd ' ' -)"
      echo "  $outlasted"
      break
    fi
    rm -rf "$temp/leg/ordinary"
    mv -f "$temp/bazel.log" "$temp/bazel.log.run$runs" 2> /dev/null || true
    echo "  run $runs: $why; again, with the deadline at $((orig_at + started_after)) s"
    at=$((orig_at + started_after)) by=$((orig_by + started_after))
    export CI_LEG_DEADLINE_MARGIN_SECONDS=$((120 - at))
    runs=$((runs + 1))
  done
}

new_case "a plain ordinary step ends with Bazel, unsignalled, and leaves no process, its timer included"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
# Nothing cuts a plain step within the 300 s: it ends when Bazel does, after ci-leg.sh's setup,
# which takes 10 to 15 s on a loaded runner and longer on an overloaded box; its deadline's timer is
# armed but falls 1740 s in, past the wait. The end-wait returns as soon as the step ends, so its
# 300 s bound costs a clean run nothing and only bounds a step that never ends.
ends_by=300 run_step "$root" "$step_text" plain
check "ci.yaml's ordinary step runs ci-leg.sh with exec" \
  "$(is "$step_text" 'exec bash .github/scripts/ci-leg.sh ordinary "$GITHUB_JOB" "1"')"
check "the step ends 0" "$(is "$status" 0)"
check "ordinary/status is Bazel's plain exit, with no cut" "$(is "$(cat "$temp/leg/ordinary/status")" 0)"
check "no SIGINT reached the stand-in" "$(is "$signals" '')"
check "no process the step started is left, the deadline's timer and the machine watch included" "$(is "$left" '')"

new_case "the runner's SIGINT and SIGTERM at the step's limit reach Bazel, twice, and the step fails and leaves nothing"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
# Times: SIGINT at 0 s, SIGTERM at 3 s (7.5 x the 0.4 gap), the runner's kill at 5.5 s. The
# stand-in would cancel 10 s after its first SIGINT, so it is running for the SIGTERM with 7 s to
# spare, and ends at that second SIGINT (STUB_END_AT_SECOND), about 2.5 s before the kill.
export STUB_CANCEL_SECONDS=10 STUB_END_AT_SECOND=true
ends_by=20 run_step "$root" "$step_text" runner
check "the stand-in Bazel got SIGINT for the runner's SIGINT and its SIGTERM" "$(is "$signals" $'SIGINT 1\nSIGINT 2')"
check "the step ends 1, before the runner's kill, so it is a failed step" "$(is "$status" 1)"
check "ordinary/status says the run was cut by a signal, with Bazel's exit" \
  "$(is "$(cat "$temp/leg/ordinary/status" 2> /dev/null)" "8 cut: the step was signalled (SIGINT, then SIGTERM) at the step's limit or the run's cancel, and Bazel was interrupted")"
check "ordinary/wall-seconds is written" "$(is "$(grep -cx '[0-9][0-9]*' "$temp/leg/ordinary/wall-seconds" 2> /dev/null)" 1)"
check "the BEP keeps the line written before the cut, and the line the cut left short" \
  "$(is "$(head -c 13 "$temp/leg/ordinary/bep.json")|$(tail -c 30 "$temp/leg/ordinary/bep.json")" '{"id":{"start|"Bazel caught interrupt signal')"
check "the step's error says a signal cut it, and that a cancelled run skips the later steps" \
  "$(contains "$err" "^::error::ci-leg: test-arm64 leg 1: the ordinary run was cut: the step was signalled (SIGINT, then SIGTERM) at the step's limit or the run's cancel; after the step's limit its evidence, upload and verdict steps run, and on a cancelled run they skip")"
check "the marker scan recognizes the running stand-in" "$(is "$seen" 1)"
check "no process the step started is left" "$(is "$left" '')"

new_case "the leg's own deadline cuts Bazel with no signal from outside, and the step fails and leaves nothing"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].step_minutes = 2'
leg service test-arm64 1
# The deadline is 2 minutes less the 100 s margin: 20 s after ci-leg.sh starts, which is the step's
# start. Its setup (the manifest reads, the machine line, the Go ledger) takes 10 to 15 s on a
# loaded runner, and ci-leg.sh's wall time starts after it. The wall-time bounds below need Bazel to
# run 11 s before its deadline, so deadline_step runs the step again where it ran less, or where the
# deadline fired during the setup. The case sends no signal unless the deadline's SIGINT never
# reaches Bazel, where run_step probes; its end-wait holds the whole deadline: 40 s after the
# launch (later as the deadline is), which it uses only when the step does not end.
export CI_LEG_DEADLINE_MARGIN_SECONDS=100 STUB_CANCEL_SECONDS=1
deadline_at=20 ends_by=40 deadline_room=11 deadline_step "$root" "$step_text" deadline
check "ci-leg.sh's setup finished before the deadline, so its SIGINT reached a running Bazel" \
  "$(is "$outlasted" '')"
check "the stand-in Bazel got one SIGINT, the deadline's" "$(is "${outlasted:-$signals}" 'SIGINT 1')"
check "the step ends 1 by itself" "$(is "${outlasted:-$status}" 1)"
check "ordinary/status says the leg's deadline cut the run" \
  "$(is "$(cat "$temp/leg/ordinary/status" 2> /dev/null)" "8 cut: the leg's deadline, $CI_LEG_DEADLINE_MARGIN_SECONDS s before the step's limit, and Bazel was interrupted")"
check "the step's error names the deadline" \
  "$(contains "$err" "^::error::ci-leg: test-arm64 leg 1: the ordinary run was cut at the leg's deadline, $CI_LEG_DEADLINE_MARGIN_SECONDS s before the step's limit; its evidence, upload and verdict steps still run, after the daily pair's step on a run that owes it, which has a limit of its own")"
# When the deadline's SIGINT reached Bazel, by the harness's poll: not before the deadline, and by
# 10 s after it, the probe's bound, which a later one would have met instead.
check "the deadline's SIGINT reached Bazel ${sigint_after:-never} s after the launch, at its $deadline_used s deadline, not sooner" \
  "$(is "${outlasted:-$( [ "${sigint_after:-x}" -ge $((deadline_used - 1)) ] 2> /dev/null && [ "$sigint_after" -le $((deadline_used + 10)) ] && echo yes)}" yes)"
# When the deadline landed: ci-leg.sh's own wall time, from before Bazel starts to after it ends.
# The floor is the deadline less the setup this run measured and 5 s, and never under 6; the
# ceiling is the deadline less that setup, plus 6 (the stand-in's 1 s to cancel and 5 s for load).
# A timer that fires at a tenth of its time writes 1 or 2 and fails the floor; one that fires late
# overshoots the ceiling.
wall=$(cat "$temp/leg/ordinary/wall-seconds" 2> /dev/null || echo none)
floor=$((deadline_used - ${started_after:-0} - 5))
[ "$floor" -ge 6 ] || floor=6
check "ordinary/wall-seconds, $wall, says the deadline landed near its $deadline_used s, less the ${started_after:-?} s setup" \
  "$(is "${outlasted:-$( [ "${wall:-x}" -ge "$floor" ] 2> /dev/null && [ "$wall" -le $((deadline_used - ${started_after:-0} + 6)) ] && echo yes)}" yes)"
check "the marker scan recognizes the running stand-in" "$(is "$seen" 1)"
check "no process the step started is left" "$(is "$left" '')"

new_case "the deadline, then the runner's SIGINT and SIGTERM: two forwards and no third"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].step_minutes = 2'
leg service test-arm64 1
# Times: the deadline's SIGINT by 10 s (this case reads no wall time, so its deadline is the short
# one), the harness's SIGINT as soon as the stand-in logs it, its SIGTERM once the stand-in logs
# that as its second. The client stays until the harness writes $STUB_HOLD, just after the
# SIGTERM, so the step is still running when that SIGTERM reaches it. Its trap's forwards are
# counted where it sends them ($forwards), so a third is caught whether or not the client still
# runs to log it; the status naming the SIGTERM shows the trap took it before the step ended. The
# step ends well inside the 40 s after the launch that `ends_by` allows, which holds the deadline
# too. Where the deadline fired during the setup, deadline_step runs the step again with both
# later.
export CI_LEG_DEADLINE_MARGIN_SECONDS=110 STUB_CANCEL_SECONDS=6 STUB_HOLD="$temp/stall/release"
deadline_at=10 ends_by=40 deadline_step "$root" "$step_text" cap
check "ci-leg.sh's setup finished before the deadline, so its SIGINT reached a running Bazel" \
  "$(is "$outlasted" '')"
check "the stand-in Bazel got two SIGINTs, never the third that kills its server" \
  "$(is "${outlasted:-$signals}" $'SIGINT 1\nSIGINT 2')"
check "the step ends 1" "$(is "${outlasted:-$status}" 1)"
check "the step sent the client two SIGINTs, never a third, counted where it sends them" \
  "$(is "${outlasted:-$forwards}" 2)"
check "ordinary/status names all three events" \
  "$(is "$(cat "$temp/leg/ordinary/status" 2> /dev/null)" "8 cut: the leg's deadline, $CI_LEG_DEADLINE_MARGIN_SECONDS s before the step's limit, then SIGINT, then SIGTERM, and Bazel was interrupted")"
check "no process the step started is left" "$(is "$left" '')"

new_case "the test step's limit missing from the manifest fails the step by name"
select_leg test-arm64 1 '["//:pass_test"]' '[]' 'del(.legs["test-arm64"]["1"].step_minutes)'
leg service test-arm64 1
leg ordinary test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the field" "$(contains "$err" "the selection manifest gives test-arm64 leg 1 the test step limit missing; want whole minutes, at least 2")"
check "runs no Bazel test" "$(is "$(count "$calls" "--build_event_json_file=$temp/leg/ordinary/bep.json")" 0)"

# broken_root <name> <text> <replacement>: a copy of the checkout whose ci-leg.sh holds the
# replacement in place of the text, which it must hold exactly once; its path in $broken.
broken_root() {
  local text rest found
  text=$(< "$root/.github/scripts/ci-leg.sh")
  rest=${text//"$2"/}
  found=$(((${#text} - ${#rest}) / ${#2}))
  check "control $1: ci-leg.sh holds the text it replaces exactly once (it holds it $found times)" "$(is "$found" 1)"
  broken="$work/broken-$1"
  rm -rf "$broken"
  cp -R "$root" "$broken"
  printf '%s\n' "${text/"$2"/"$3"}" > "$broken/.github/scripts/ci-leg.sh"
}

new_case "control: with no deadline timer, nothing from outside cuts Bazel, and the step does not end"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].step_minutes = 2'
leg service test-arm64 1
# A working timer would have cut it by 10 s after the launch, and the client ends a second later;
# this copy is still running when the 13 s window ends. That holds only for a Bazel that was
# running before that deadline, so where ci-leg.sh's setup ran past it, the control runs again
# with the deadline and the window later by the setup it measured, up to 3 runs.
broken_root no-timer $'    kill -USR1 "$$" 2> /dev/null || true\n' $'    :\n'
ctl_at=10 ctl_by=13 ctl_runs=1
while :; do
  export CI_LEG_DEADLINE_MARGIN_SECONDS=$((120 - ctl_at)) STUB_CANCEL_SECONDS=1
  ends_by=$ctl_by leftovers_by=1 run_step "$broken" "$step_text" deadline
  { [ "$ready" = yes ] && [ $((started_after + 1)) -lt "$ctl_at" ]; } && break
  { [ "$ctl_runs" -lt 3 ] && [ $((10 + started_after)) -le 100 ]; } || break
  echo "  control run $ctl_runs: its Bazel started $started_after s after the step, not before the $ctl_at s deadline; again, with the deadline at $((10 + started_after)) s"
  ctl_at=$((10 + started_after)) ctl_by=$((13 + started_after)) ctl_runs=$((ctl_runs + 1))
done
check "the stand-in Bazel ran before the $ctl_at s deadline a working timer would have had" \
  "$(is "$( [ "$ready" = yes ] && [ $((started_after + 1)) -lt "$ctl_at" ] && echo yes)" yes)"
check "the stand-in Bazel ran, so a working timer had a client to cut" "$(is "$seen" 1)"
check "the stand-in Bazel got no SIGINT" "$(is "$signals" '')"
check "the step did not end" "$(is "$status" running)"
check "processes the step started are left" "$(is "$( [ -n "$left" ] && echo yes)" yes)"

# Its SIGINT lands about 2 s in, so it can arrive after the client's subshell has exec'd the
# stand-in but before the stand-in sets its SIGINT trap, where the default action kills it: the
# status is 130 then and 8 once the trap is set. (A SIGINT before the exec is lost, since bash
# starts an async subshell with SIGINT ignored; the stand-in then never starts its cancel, and
# this control's checks fail.)
new_case "control: a timer that fires at a tenth of its time cuts too early, and the wall time says so"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].step_minutes = 2'
leg service test-arm64 1
export CI_LEG_DEADLINE_MARGIN_SECONDS=100 STUB_CANCEL_SECONDS=1
broken_root early-deadline $'  remaining=$((step_minutes * 60 - margin - SECONDS))\n' \
  $'  remaining=$(((step_minutes * 60 - margin - SECONDS) / 10))\n'
ends_by=40 run_step "$broken" "$step_text" deadline
check "the copy still cuts the run at a deadline" \
  "$(contains "$(cat "$temp/leg/ordinary/status" 2> /dev/null)" "^\(8\|130\) cut: the leg's deadline, 100 s before the step's limit, and Bazel was interrupted$")"
wall=$(cat "$temp/leg/ordinary/wall-seconds" 2> /dev/null || echo none)
check "its ordinary/wall-seconds, $wall, is below 6 s, the least floor the deadline case holds" \
  "$(is "$( [ "${wall:-x}" -lt 6 ] 2> /dev/null && echo yes)" yes)"

new_case "control: the step without exec leaves Bazel running and never signalled"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
export STUB_CANCEL_SECONDS=10 STUB_END_AT_SECOND=true
ends_by=20 leftovers_by=1 run_step "$root" "${step_text#exec }" runner
check "the copy runs ci-leg.sh under the runner's shell" "$(is "${step_text#exec }" 'bash .github/scripts/ci-leg.sh ordinary "$GITHUB_JOB" "1"')"
check "the stand-in Bazel got no SIGINT" "$(is "$signals" '')"
check "processes the step started are left" "$(is "$( [ -n "$left" ] && echo yes)" yes)"

new_case "control: Bazel run in the foreground, with no trap or forward, is never signalled"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
export STUB_CANCEL_SECONDS=10 STUB_END_AT_SECOND=true
broken_root foreground $'  (exec bazel --bazelrc="$rc" test --config=ci "${fresh[@]}" "${fast[@]}" --experimental_remote_cache_eviction_retries=0 \\\n    --build_event_json_file="$legdir/ordinary/bep.json" --nobuild_event_json_file_path_conversion \\\n    --nozip_undeclared_test_outputs --target_pattern_file="$part") &\n  pid=$!\n  trap \'forward_cut SIGINT\' INT\n  trap \'forward_cut SIGTERM\' TERM\n' \
  $'  bazel --bazelrc="$rc" test --config=ci "${fresh[@]}" "${fast[@]}" --experimental_remote_cache_eviction_retries=0 \\\n    --build_event_json_file="$legdir/ordinary/bep.json" --nobuild_event_json_file_path_conversion \\\n    --nozip_undeclared_test_outputs --target_pattern_file="$part" || status=$?\n  pid=$!\n'
ends_by=20 leftovers_by=1 run_step "$broken" "$step_text" runner
check "the stand-in Bazel got no SIGINT" "$(is "$signals" '')"
check "ordinary/status is not written" "$(is "$( [ -e "$temp/leg/ordinary/status" ] && echo written)" '')"
check "processes the step started are left" "$(is "$( [ -n "$left" ] && echo yes)" yes)"

new_case "control: a bare wait under set -e ends the step at the first signal, with no status"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
export STUB_CANCEL_SECONDS=10 STUB_END_AT_SECOND=true
broken_root bare-wait $'  while :; do\n    status=0\n    wait "$pid" || status=$?\n    kill -0 "$pid" 2> /dev/null || break\n  done\n' \
  $'  wait "$pid"\n'
ends_by=20 leftovers_by=1 run_step "$broken" "$step_text" runner
check "the stand-in Bazel got the first SIGINT alone" "$(is "$signals" 'SIGINT 1')"
check "ordinary/status is not written" "$(is "$( [ -e "$temp/leg/ordinary/status" ] && echo written)" '')"
check "processes the step started are left" "$(is "$( [ -n "$left" ] && echo yes)" yes)"

new_case "a fresh named-job dispatch adds --nocache_test_results, and a value it does not know is refused"
event=workflow_dispatch ref=refs/heads/feature
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.route = "named"'
leg service test-arm64 1
export CI_LEG_FRESH=true
leg ordinary test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "the run takes --nocache_test_results" "$(contains "$calls" "test --config=ci --nocache_test_results $lost_flags --build_event_json_file=")"
export CI_LEG_FRESH=yes
leg ordinary test-arm64 1
check "CI_LEG_FRESH=yes exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "CI_LEG_FRESH is yes; want true, false or empty")"

new_case "a pull request's ordinary run keeps to the fast tests, and a group's and a full run's carry neither filter"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
leg ordinary test-arm64 1
check "pull_request: exits 0" "$(is "$status" 0)"
check "pull_request: the run takes both filters, once" \
  "$(is "$(count "$calls" "test --config=ci $fast_flags $lost_flags --build_event_json_file=$temp/leg/ordinary/bep.json")" 1)"
for routed in "group merge_group refs/heads/gh-readonly-queue/main/pr-7-$head_sha" "full schedule refs/heads/main"; do
  read -r route event ref <<<"$routed"
  rm -f "$temp/bazel.log"
  select_leg test-arm64 1 '["//:pass_test"]' '[]' ".route = \"$route\""
  leg ordinary test-arm64 1
  check "$route: exits 0" "$(is "$status" 0)"
  check "$route: the run takes neither filter" \
    "$(is "$(count "$calls" "--test_timeout_filters")$(count "$calls" "--test_tag_filters")" 00)"
  check "$route: the run is the plain ordinary run" \
    "$(is "$(count "$calls" "test --config=ci $lost_flags --build_event_json_file=$temp/leg/ordinary/bep.json")" 1)"
done
# The control: a copy whose fast_only keys on the group route instead adds no filter on a pull
# request.
event=pull_request ref=refs/pull/7/merge
select_leg test-arm64 1 '["//:pass_test"]'
rm -f "$temp/bazel.log"
broken_root fast-route '[ "$(field route)" = pull_request ]' '[ "$(field route)" = group ]'
saved_root=$root root=$broken
leg ordinary test-arm64 1
root=$saved_root
check "control fast-route: the pull request's run takes neither filter" \
  "$(is "$(count "$calls" "--test_timeout_filters")$(count "$calls" "--test_tag_filters")" 00)"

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

ready() {
  event=schedule ref=refs/heads/main daily_pair=true
  select_leg "$1" "$2" "$3" "$4"
  leg validate "$1" "$2"
  leg service "$1" "$2"
  export STUB_ORDINARY_BEP="$shapes/cold/bep.json" STUB_FRESH_BEP="$shapes/cold/bep.json"
  export LEGION_RUN_FUZZ_ITERS='' LEGION_KEPT_PROPERTY_RUNS=''
  leg ordinary "$1" "$2"
  leg evidence "$1" "$2" ordinary
}

new_case "the daily pair: one run from nothing and one comparator call over the whole set"
ready test-arm64 1 '["//:pass_test", "//:reports_test"]' '["//:pass_test", "//:reports_test"]'
leg daily test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "writes the set" "$(is "$(cat "$temp/leg/daily/set.txt")" "//:pass_test
//:reports_test")"
check "the run from nothing has its own output base, reads the frozen file, no cache and no cached result, makes no symlink, and writes its own BEP" \
  "$(has "$calls" "--output_base=$temp/bazel-from-nothing --bazelrc=$temp/runtime.bazelrc test --config=ci --remote_cache= --noremote_accept_cached --noremote_upload_local_results --nocache_test_results --experimental_convenience_symlinks=ignore --build_event_json_file=$temp/leg/fresh/bep.json --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --target_pattern_file=$temp/leg/daily/set.txt")"
check "one run from nothing" "$(is "$(count "$calls" "--build_event_json_file=$temp/leg/fresh/bep.json")" 1)"
check "the ordinary run's output base is not that one" "$(is "$(count "$calls" "--output_base=")" 2)"
check "its server is stopped after it" "$(has "$calls" "--output_base=$temp/bazel-from-nothing --bazelrc=$temp/runtime.bazelrc shutdown")"
check "the captured cold shape took no action from a cache" \
  "$(is "$([ -f "$temp/leg/fresh/cache-hits.txt" ] && wc -c < "$temp/leg/fresh/cache-hits.txt" | tr -d ' ')" 0)"
check "the fresh run's environment holds the step's empty fuzz and property values, the base and the event" \
  "$(is "$(count "$calls" "env LEGION_RUN_FUZZ_ITERS= LEGION_KEPT_PROPERTY_RUNS= LEGION_BASE_SHA=$base_sha GITHUB_EVENT_NAME=schedule CI_COMPARISON_KIND=unset")" 2)"
check "records the fresh run's status" "$(is "$(cat "$temp/leg/fresh/status")" 0)"
check "keeps the fresh run's evidence" "$(is "$(wc -l < "$temp/leg/fresh/test-results.jsonl" | tr -d ' ')" 3)"
check "the fresh run keeps its own Go ledger: the set as its targets.txt, and its BEP" \
  "$(is "$(cat "$temp/leg/fresh/go-test-events/bazel/invocations.jsonl") $(paste -sd ' ' "$temp/leg/fresh/go-test-events/bazel/test-arm64-1/targets.txt") $(cmp -s "$temp/leg/fresh/bep.json" "$temp/leg/fresh/go-test-events/bazel/test-arm64-1/bep.json" && echo same)" \
    '{"name":"test-arm64-1"} //:pass_test //:reports_test same')"
check "one comparator call, a --target for each label of the set" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc --noblock_for_lock run --config=ci //tools/bazelci/cmd/bazel-cache -- daily --cached-bep $temp/leg/ordinary/bep.json --fresh-bep $temp/leg/fresh/bep.json --suite test-arm64-1 --target //:pass_test --target //:reports_test --artifacts $temp/leg/daily")"
check "only one" "$(is "$(count "$calls" "bazel-cache -- daily")" 1)"
check "records the comparator's status and output" \
  "$(is "$(cat "$temp/leg/daily/status") $(count "$(cat "$temp/leg/daily/comparison.txt")" "same //:")" "0 2")"
leg verdict test-arm64 1
check "verdict exits 0" "$(is "$status" 0)"
check "verdict judges the fresh run over the set" \
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc --noblock_for_lock run --config=ci //tools/bazelci/cmd/bazel-cache -- verdict --command test --requested $temp/leg/daily/set.txt --action-logs $temp/leg/fresh/action-stderr $temp/leg/fresh/bep.json")"

new_case "a comparator difference fails the leg verdict"
ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
export STUB_DAILY_EXIT=1
leg daily test-arm64 1
check "the daily step exits 0" "$(is "$status" 0)"
check "records 1" "$(is "$(cat "$temp/leg/daily/status")" 1)"
leg verdict test-arm64 1
check "verdict exits 1" "$(is "$status" 1)"
check "names the comparator's status" "$(contains "$err" "the daily comparator's status is 1, not 0")"

new_case "a comparator that met a held lock fails the leg verdict, naming the lock"
ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
export STUB_DAILY_EXIT=9
leg daily test-arm64 1
check "the daily step exits 0" "$(is "$status" 0)"
check "records 9" "$(is "$(cat "$temp/leg/daily/status")" 9)"
leg verdict test-arm64 1
check "verdict exits 1" "$(is "$status" 1)"
check "names the held lock" "$(contains "$err" "the daily comparator did not run: the leg's Bazel server still ran another command")"

cache_hit_case() {
  new_case "a run from nothing that $1 fails the leg verdict"
  ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
  jq -c "$2" "$shapes/cold/bep.json" > "$temp/edited-bep.json"
  export STUB_FRESH_BEP="$temp/edited-bep.json"
  leg daily test-arm64 1
  check "the daily step exits 0" "$(is "$status" 0)"
  check "records it" "$(contains "$(cat "$temp/leg/fresh/cache-hits.txt")" "$3")"
  leg verdict test-arm64 1
  check "verdict exits 1" "$(is "$status" 1)"
  check "names it" "$(contains "$err" "the run from nothing is no run from nothing: $3")"
}
cache_hit_case "a remote cache served" \
  'if .id.buildMetrics then .buildMetrics.actionSummary.runnerCount += [{"name": "remote cache hit", "count": 4, "execKind": "Remote"}] else . end' \
  "4 action(s) from a remote cache hit"
cache_hit_case "its output base's action cache served" \
  'if .id.buildMetrics then .buildMetrics.actionSummary.actionCacheStatistics.hits = 19 else . end' \
  "19 hit(s) in the action cache of its output base"
cache_hit_case "left no build metrics" 'select(.id.buildMetrics == null)' "the run from nothing left no build metrics in"
cache_hit_case "left no action summary" 'if .id.buildMetrics then del(.buildMetrics.actionSummary) else . end' \
  "the run from nothing left no action summary in its build metrics"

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

new_case "CI_DAILY_PAIR, not the event, says a pair is owed"
ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
event=workflow_dispatch ref=refs/heads/feature
leg verdict test-arm64 1
check "a dispatch that owes it fails without it" "$(is "$status" 1)"
check "names the missing pair" "$(contains "$err" "a daily pair is owed and the daily step left neither")"
daily_pair=false event=schedule ref=refs/heads/main
leg verdict test-arm64 1
check "a run that owes none passes without it" "$(is "$status" 0)"
daily_pair=yes
leg verdict test-arm64 1
check "a value it does not know exits 1" "$(is "$status" 1)"
check "names the value" "$(contains "$err" "CI_DAILY_PAIR is yes; want true, false or empty")"

new_case "after a failed ordinary run the pair still runs"
export STUB_ORDINARY_EXIT=1
ready test-arm64 1 '["//:pass_test"]' '["//:pass_test"]'
leg daily test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "the ordinary status is kept" "$(is "$(cat "$temp/leg/ordinary/status")" 1)"
check "the fresh run and the comparator ran" \
  "$(is "$(count "$calls" "--build_event_json_file=$temp/leg/fresh/bep.json") $(count "$calls" "bazel-cache -- daily")" "1 1")"

# ------------------------------------------------------------------------- prepare and usage

smoke_test=//packages/envoy/internal/smoke:smoke_test
held_port_test=//packages/envoy/infra/host:host_pulumilive_test
smoke_tag=legion-envoy-smoke:$head_sha
held_port_tag=legion-envoy-smoke-heldport:$head_sha
merge_order_test=//packages/daemon/internal/api:api_merge_order_test
api_pg_tools_test=//packages/envoy/internal/dispatch/api:api_test
smoke_role_test=//packages/pi-envoy:smoke_role_takeover
nats_stall_test=//packages/envoy-client:bun_test_nats_stall
stack_bin=envoy-stack-bin
omp_test=//packages/daemon/internal/podsafety:podsafety_test
omp_dir=omp-$omp_digest
# with_omp: the jq edit of a leg's entry whose env_inherit holds LEGION_TEST_OMP, as targets.py
# writes it where a test of the part, or a rule its data reaches, declares the variable.
with_omp() { echo ".legs[\"$1\"][\"1\"].bun_checkout = true | .legs[\"$1\"][\"1\"].env_inherit = [\"HOME\", \"LEGION_TEST_OMP\"]"; }
# inherits_all: STUB_INHERITS's lines for each of the three variables prepare asks about, two tests
# for the last, and the contract order, which the merge-order wrapper's inner links.
inherits_all="ENVOY_SMOKE_IMAGE $smoke_test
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
query attr(env_inherit, \"\\bENVOY_SMOKE_IMAGE\\b\", set(\"//:pass_test\" \"//:reports_test\"))
query --query_file=$temp/ci-leg-part.query --output=label
query attr(env_inherit, \"\\bENVOY_SMOKE_HELD_PORT_IMAGE\\b\", set(\"//:pass_test\" \"//:reports_test\"))
query --query_file=$temp/ci-leg-part.query --output=label
query attr(env_inherit, \"\\bLEGION_ENVOY_STACK_BIN\\b\", set(\"//:pass_test\" \"//:reports_test\"))
query --query_file=$temp/ci-leg-part.query --output=label
query attr(x_defs, \"\\bSTABLE_DAEMON_CONTRACT_ORDER\\b\", deps(set(\"//:pass_test\" \"//:reports_test\"), 1))
query --query_file=$temp/ci-leg-part.query --output=streamed_jsonproto --noproto:rule_inputs_and_outputs --noproto:locations --proto:output_rule_attrs=data,tags
query let p = set(\"//:pass_test\" \"//:reports_test\") in kind(\"(go|sh|service|timed_service)_test rule\", \$p) + attr(tags, \"\\bci-inner\\b\", kind(\"^go_test(_binary)? rule\$\", labels(data, \$p)))")"
check "lists no Go test of a part that holds none" "$(is "$(test -f "$temp/leg/go-tests" && wc -c < "$temp/leg/go-tests" | tr -d ' ')" 0)"
check "builds no test2json, and records none" \
  "$(is "$(count "$calls" //bazel/go:test2json) $(test -e "$temp/leg/test2json" && echo record)" "0 ")"
check "runs no Docker command" "$(is "$docker_calls" "")"
check "records no image" "$(is "$(test -e "$temp/leg/images" && echo yes || echo no)" no)"
check "runs no go, and builds no Envoy stack" "$(is "$go_calls" "")"
check "records no stack directory, and makes none" \
  "$(is "$(test -e "$temp/leg/envoy-stack" && echo record) $(test -e "$temp/$stack_bin" && echo directory)" " ")"
check "records no Oh My Pi, and lays none out" \
  "$(is "$(test -e "$temp/leg/omp" && echo record) $(test -e "$temp/$omp_dir" && echo directory)" " ")"
check "runs neither the Runner.Worker case nor the client's install" "$(is "$script_calls" "")"
check "fetches no history, and writes no stamp option or record" \
  "$(is "$git_calls $(test -e "$temp/runtime.bazelrc.d/stamp.bazelrc" && echo option) $(test -e "$temp/leg/stamp" && echo record)" "  ")"

new_case "prepare runs no go for a part with labels under //tools"
# legion-carry_test and carry_test once built legion-carry with the host go and GOPROXY=off, so
# prepare downloaded the tools module's modules wherever the part held a //tools label. They run
# the binary Bazel built now, and no part makes prepare run go.
for labels in '["//:pass_test", "//tools/moves/registry:registry_test"]' '["//tools:bazelci_test"]' \
  '["//tools/moves/cmd/legion-carry:legion-carry_test", "//tools/moves/internal/carry:carry_test"]'; do
  select_leg test-arm64 1 "$labels" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
  export STUB_INHERITS=$inherits_all
  rm -f "$temp/go.log"
  leg prepare test-arm64 1
  check "exits 0 for $labels" "$(is "$status" 0)"
  check "runs no go for $labels" "$(is "$go_calls" "")"
done

new_case "prepare lists direct and service-wrapped Go tests without their internal runners"
select_leg test-arm64 1 '["//pkg:harness_test", "//pkg:plain_test", "//pkg:wrapped_test", "//pkg:service_test", "//pkg:timed_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
# The public service and timed-service rules also hold their ci-inner Go test directly in data.
rule() {
  jq -nc --arg name "$1" --arg class "$2" --argjson tags "$3" --argjson data "$4" \
    '{type: "RULE", rule: {name: $name, ruleClass: $class, attribute: [
      {name: "tags", stringListValue: $tags}, {name: "data", stringListValue: $data}]}}'
}
{
  rule //pkg:harness_test sh_test '[]' '["//pkg:harness.test.sh", "//bazel/sh:harness.sh"]'
  rule //pkg:plain_test go_test '[]' '["//pkg:all_files", "//:bazel_pins"]'
  rule //pkg:wrapped_test sh_test '["deadline:900"]' '["//pkg:wrapped_test_inner", "//pkg:all_files", "//:bazel_pins"]'
  rule //pkg:wrapped_test_inner go_test_binary '["ci-inner"]' '["//pkg:all_files", "//:bazel_pins"]'
  rule //pkg:service_test service_test '[]' '["//pkg:service_test_inner"]'
  rule //pkg:service_test_inner go_test '["ci-inner", "manual"]' '["//pkg:all_files"]'
  rule //pkg:timed_test timed_service_test '["deadline:900"]' '["//pkg:timed_test_inner", "//pkg:timed_test_service"]'
  rule //pkg:timed_test_inner go_test_binary '["ci-inner"]' '["//pkg:all_files"]'
} > "$temp/graph.jsonl"
export STUB_GRAPH=$temp/graph.jsonl
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "lists public Go targets, never the harness or the inners" \
  "$(is "$(cat "$temp/leg/go-tests")" "//pkg:plain_test
//pkg:wrapped_test
//pkg:service_test
//pkg:timed_test")"
check "builds the Go SDK's test2json for the evidence step's conversion" \
  "$(is "$(grep -c -x -F 'build --config=ci //bazel/go:test2json' <<<"$calls" || true)" 1)"
check "copies it out of Bazel's output tree and records its path in leg/test2json" \
  "$(is "$(cat "$temp/leg/test2json") $("$temp/test2json" -t)" "$temp/test2json stand-in test2json -t")"
check "runs no go" "$(is "$go_calls" "")"
leg prepare test-arm64 1
check "a second prepare in the same RUNNER_TEMP exits 0, replacing the read-only copy" "$(is "$status" 0)"
check "  and records it again" "$(is "$(cat "$temp/leg/test2json")" "$temp/test2json")"
export STUB_FAILING_BUILD=//bazel/go:test2json
leg prepare test-arm64 1
check "a failed build of it leaves prepare passing, so the tests still run" "$(is "$status" 0)"
check "  warns, naming it and the evidence step's failure" \
  "$(contains "$err" "::warning::ci-leg: test-arm64 leg 1: building //bazel/go:test2json failed, so the evidence step fails when it has a Go result to convert")"
check "  and leaves no leg/test2json, which the evidence step then names" \
  "$(is "$(test -e "$temp/leg/test2json" && echo record || echo none)" none)"
unset STUB_FAILING_BUILD

# The run's Go ledger, which tools/bazelci/cmd/ci-test-results reads from the run's
# go-test-events/: ordinary writes invocations.jsonl, targets.txt and an empty executed.jsonl
# before Bazel starts; evidence adds bep.json and go-targets.txt, the Go results the BEP
# configured. A Go service_test, whose data holds its ci-inner go_test, is one; a shell
# service_test is not.
new_case "the evidence step keeps the Go ledger: a service-wrapped Go test is listed, a shell service test is not"
select_leg test-arm64 1 '["//pkg:plain_test", "//pkg:service_test", "//pkg:shell_service_test"]' '[]' \
  '.legs["test-arm64"]["1"].bun_checkout = true'
{
  rule //pkg:plain_test go_test '[]' '["//pkg:all_files"]'
  rule //pkg:service_test service_test '[]' '["//pkg:service_test_inner", "//pkg:service_test_run"]'
  rule //pkg:service_test_inner go_test '["ci-inner", "manual"]' '["//pkg:all_files"]'
  rule //pkg:shell_service_test service_test '[]' '["//pkg:shell_service_test_run", "//pkg:harness.test.sh"]'
} > "$temp/graph.jsonl"
export STUB_GRAPH=$temp/graph.jsonl
# Every result served from the cache, so leg-evidence.sh converts none and needs no test.log.
{
  jq -nc '{id: {started: {}}, started: {uuid: "go-ledger"}}'
  for configured in "//pkg:plain_test go_test" "@@//pkg:service_test service_test" "//pkg:shell_service_test service_test"; do
    read -r label kind <<<"$configured"
    jq -nc --arg label "$label" --arg kind "$kind rule" '{id: {targetConfigured: {label: $label}}, configured: {targetKind: $kind}}'
    jq -nc --arg label "$label" '{id: {testResult: {label: $label, run: 1, shard: 1, attempt: 1}},
      testResult: {status: "PASSED", executionInfo: {cachedRemotely: true}}}'
  done
  jq -nc '{id: {buildFinished: {}}, finished: {overallSuccess: true, exitCode: {name: "SUCCESS"}}, lastMessage: true}'
} > "$temp/go-ledger-bep.json"
export STUB_ORDINARY_BEP=$temp/go-ledger-bep.json
leg prepare test-arm64 1
check "prepare exits 0" "$(is "$status" 0)"
leg service test-arm64 1
leg ordinary test-arm64 1
ledger="$temp/leg/ordinary/go-test-events/bazel"
check "ordinary names the one invocation before Bazel starts" "$(is "$(cat "$ledger/invocations.jsonl")" '{"name":"test-arm64-1"}')"
check "its targets.txt is the part" "$(is "$(cat "$ledger/test-arm64-1/targets.txt")" "$(cat "$temp/ci-targets/parts/test-arm64-1.txt")")"
check "its executed.jsonl starts empty" "$(is "$(test -f "$ledger/test-arm64-1/executed.jsonl" && wc -c < "$ledger/test-arm64-1/executed.jsonl" | tr -d ' ')" 0)"
check "ordinary writes no go-targets.txt" "$(is "$(test -e "$ledger/test-arm64-1/go-targets.txt" && echo yes || echo no)" no)"
leg evidence test-arm64 1 ordinary
check "evidence exits 0" "$(is "$status" 0)"
check "keeps the run's BEP beside the ledger" "$(cmp -s "$temp/go-ledger-bep.json" "$ledger/test-arm64-1/bep.json" && echo true || echo false)"
check "go-targets.txt lists the go_test and the service-wrapped Go test" \
  "$(is "$(cat "$ledger/test-arm64-1/go-targets.txt")" "//pkg:plain_test
//pkg:service_test")"
check "and not the shell service test" "$(is "$(count "$(cat "$ledger/test-arm64-1/go-targets.txt")" shell_service_test)" 0)"
check "nor any other invocation" "$(is "$(find "$ledger" -mindepth 1 -maxdepth 1 -type d -printf '%f\n')" test-arm64-1)"

new_case "a leg that runs no bazel test writes no Go ledger"
select_leg test-arm64 1 '[]'
leg ordinary test-arm64 1
leg evidence test-arm64 1 ordinary
check "evidence exits 0" "$(is "$status" 0)"
check "no go-test-events at all" "$(is "$(test -e "$temp/leg/ordinary/go-test-events" && echo yes || echo no)" no)"

new_case "a run that left no BEP keeps only its pre-execution ledger"
select_leg test-arm64 1 '["//:pass_test"]'
leg service test-arm64 1
leg ordinary test-arm64 1
leg evidence test-arm64 1 ordinary
check "evidence exits 0" "$(is "$status" 0)"
ledger="$temp/leg/ordinary/go-test-events/bazel/test-arm64-1"
check "targets.txt names the part, so the missing BEP reads as missing, not as an empty run" "$(is "$(cat "$ledger/targets.txt")" //:pass_test)"
check "no bep.json and no go-targets.txt" \
  "$(is "$(test -e "$ledger/bep.json" && echo bep)$(test -e "$ledger/go-targets.txt" && echo go)" "")"

new_case "evidence of a run other than ordinary or fresh is a usage error"
leg evidence test-arm64 1 daily
check "exits 2" "$(is "$status" 2)"
check "names it" "$(contains "$err" "evidence keeps an ordinary or a fresh run, not daily")"

# The image cases run in test-x86_64's image leg, its last (15 here, the job's most), where
# targets.py puts every reader; prepare follows the part's inheritors whatever its job and leg.
listener_build="test --config=ci --nocache_test_results --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE //packages/envoy:smoke_image"
held_port_build="test --config=ci --test_timeout=900 --test_env=ENVOY_SMOKE_IMAGE --test_env=ENVOY_SMOKE_HELD_PORT_IMAGE //packages/envoy/infra/host/heldportwrapper:heldport_image"

new_case "prepare builds the listener image in the leg for a reader and exports it to ordinary"
select_leg test-x86_64 15 "[\"//:pass_test\", \"$smoke_test\"]" '[]' '.legs["test-x86_64"]["15"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-x86_64 15
check "exits 0" "$(is "$status" 0)"
check "builds the listener image once, with no cached result, and no held-port image" \
  "$(is "$(grep '^test ' <<<"$calls")" "$listener_build")"
check "the build receives the head's tag" \
  "$(is "$(grep '^images ' <<<"$calls")" "images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=unset")"
check "loads no archive: Docker only reads the built image's ID and platform" \
  "$(is "$docker_calls" "image inspect --format {{.Id}} {{.Os}}/{{.Architecture}} $smoke_tag")"
check "names the image's ID and platform" "$(contains "$out" "ENVOY_SMOKE_IMAGE=$smoke_tag is sha256:0*7, linux/amd64")"
check "records the tag and reader" "$(is "$(cat "$temp/leg/images")" "ENVOY_SMOKE_IMAGE=$smoke_tag $smoke_test")"
leg service test-x86_64 15
rm -f "$temp/bazel.log"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-x86_64 15
check "ordinary receives the tag" \
  "$(is "$(grep '^images ' <<<"$calls")" "images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=unset")"
check "ordinary builds no image again" "$(is "$(count "$calls" "//packages/envoy:smoke_image")" 0)"

new_case "prepare builds the listener image, then the held-port image on it"
select_leg test-x86_64 15 "[\"$held_port_test\"]" '[]' '.legs["test-x86_64"]["15"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-x86_64 15
check "exits 0" "$(is "$status" 0)"
check "builds the listener image, then the held-port image" \
  "$(is "$(grep '^test ' <<<"$calls")" "$listener_build
$held_port_build")"
check "the held-port build receives both tags" \
  "$(is "$(grep '^images ' <<<"$calls")" "images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=unset
images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=$held_port_tag")"
check "records both images" "$(is "$(cat "$temp/leg/images")" "ENVOY_SMOKE_IMAGE=$smoke_tag $held_port_test
ENVOY_SMOKE_HELD_PORT_IMAGE=$held_port_tag $held_port_test")"
check "reads each built image's ID and platform" \
  "$(is "$docker_calls" "image inspect --format {{.Id}} {{.Os}}/{{.Architecture}} $smoke_tag
image inspect --format {{.Id}} {{.Os}}/{{.Architecture}} $held_port_tag")"
leg service test-x86_64 15
rm -f "$temp/bazel.log"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-x86_64 15
check "ordinary receives both tags" \
  "$(is "$(grep '^images ' <<<"$calls")" "images ENVOY_SMOKE_IMAGE=$smoke_tag ENVOY_SMOKE_HELD_PORT_IMAGE=$held_port_tag")"
check "ordinary builds neither image again" "$(is "$(count "$calls" "_image")" 0)"

new_case "a failed listener image build fails the leg before a held-port build"
select_leg test-x86_64 15 "[\"$held_port_test\"]" '[]' '.legs["test-x86_64"]["15"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_FAILING_BUILD=//packages/envoy:smoke_image
leg prepare test-x86_64 15
check "exits 1" "$(is "$status" 1)"
check "names the listener build" \
  "$(contains "$err" "building the image ENVOY_SMOKE_IMAGE=$smoke_tag (//packages/envoy:smoke_image) failed")"
check "builds no held-port image" "$(is "$(count "$calls" "heldport_image")" 0)"
check "records no image" "$(is "$(test -e "$temp/leg/images" && echo yes || echo no)" no)"

new_case "a failed held-port image build fails the leg"
select_leg test-x86_64 15 "[\"$held_port_test\"]" '[]' '.legs["test-x86_64"]["15"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_FAILING_BUILD=//packages/envoy/infra/host/heldportwrapper:heldport_image
leg prepare test-x86_64 15
check "exits 1" "$(is "$status" 1)"
check "names the held-port build" "$(contains "$err" "building the image ENVOY_SMOKE_HELD_PORT_IMAGE=$held_port_tag")"
check "records only the listener image" "$(is "$(cat "$temp/leg/images")" "ENVOY_SMOKE_IMAGE=$smoke_tag $held_port_test")"

new_case "a built image on another platform than linux/amd64 fails the leg by name"
select_leg test-x86_64 15 "[\"$smoke_test\"]" '[]' '.legs["test-x86_64"]["15"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_IMAGE_PLATFORM=linux/arm64
leg prepare test-x86_64 15
check "exits 1" "$(is "$status" 1)"
check "names the image, its platform and the platform its readers run" \
  "$(contains "$err" "the image $smoke_tag that //packages/envoy:smoke_image built is \"sha256:0*7 linux/arm64\", not one image ID on linux/amd64")"
check "records no image" "$(is "$(test -e "$temp/leg/images" && echo yes || echo no)" no)"

new_case "a build after which Docker holds no image of the tag fails the leg by name"
select_leg test-x86_64 15 "[\"$smoke_test\"]" '[]' '.legs["test-x86_64"]["15"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_IMAGE_MISSING=1
leg prepare test-x86_64 15
check "exits 1" "$(is "$status" 1)"
check "names the image target and the missing tag" \
  "$(contains "$err" "//packages/envoy:smoke_image built, but Docker holds no image $smoke_tag")"
check "records no image" "$(is "$(test -e "$temp/leg/images" && echo yes || echo no)" no)"

# The held-port image target inherits both image variables, so a part that held it would have
# prepare build it for itself, and the ordinary run build it again: the image targets carry
# ci-shared-image, which no route selects, and a part that holds one fails before any build.
held_port_image=//packages/envoy/infra/host/heldportwrapper:heldport_image
new_case "a part that holds an image target prepare builds fails by name, before any build"
for image in "$held_port_image" //packages/envoy:smoke_image; do
  new_case "  $image"
  select_leg test-x86_64 15 "[\"$held_port_test\", \"$image\"]" '[]' '.legs["test-x86_64"]["15"].bun_checkout = true'
  export STUB_INHERITS="$inherits_all
ENVOY_SMOKE_IMAGE $image
ENVOY_SMOKE_HELD_PORT_IMAGE $image"
  leg prepare test-x86_64 15
  check "exits 1" "$(is "$status" 1)"
  check "names the image target" \
    "$(contains "$err" "the part holds $image, an image target this step builds for the tests that read its image, so the ordinary run would build it again")"
  check "builds no image" "$(is "$(grep -c '^test ' <<<"$calls" || true)" 0)"
  check "records no image" "$(is "$(test -e "$temp/leg/images" && echo yes || echo no)" no)"
done

new_case "a part with no image reader builds no image, in an x86_64 leg or a browser leg"
for job in test-x86_64 test-browser; do
  new_case "  $job"
  select_leg "$job" 1 '["//:pass_test"]' '[]' ".legs[\"$job\"][\"1\"].bun_checkout = true"
  export STUB_INHERITS=$inherits_all
  leg prepare "$job" 1
  check "exits 0" "$(is "$status" 0)"
  check "runs no Bazel test, so builds no image" "$(is "$(grep -c '^test ' <<<"$calls" || true)" 0)"
  check "runs no Docker command" "$(is "$docker_calls" "")"
  check "records no image" "$(is "$(test -e "$temp/leg/images" && echo yes || echo no)" no)"
  check "runs the class's Playwright preparation over the leg's manifest entry" \
    "$(is "$script_calls" "dispatch-e2e-prepare.sh $temp/ci-targets/selection.json $job 1")"
done

new_case "prepare materializes the Bazel-built Envoy stack once for inheriting tests"
select_leg test-arm64 1 "[\"//:pass_test\", \"$smoke_role_test\", \"$nats_stall_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "says which tests use the stack" \
  "$(is "$(has "$out" "  $smoke_role_test") $(has "$out" "  $nats_stall_test")" "true true")"
check "builds the graph input once" "$(has "$calls" "build --config=ci //packages/envoy:envoy_stack_binaries")"
check "does not build the stack with host go" "$(is "$go_calls" "")"
check "copies the executables" "$(is "$(test -x "$temp/$stack_bin/listener" && test -x "$temp/$stack_bin/natsd" && test -x "$temp/$stack_bin/fixturebuckets" && echo yes || echo no)" yes)"
check "records the variable, its directory and the tests it built them for" \
  "$(is "$(cat "$temp/leg/envoy-stack")" "LEGION_ENVOY_STACK_BIN=$temp/$stack_bin $smoke_role_test $nats_stall_test")"
check "writes no runtime.bazelrc line for it" \
  "$(is "$(test -e "$temp/runtime.bazelrc.d/envoy-stack.bazelrc" && echo yes || echo no)" no)"
leg service test-arm64 1
check "the service step exits 0" "$(is "$status" 0)"
check "the frozen runtime.bazelrc does not hold the variable" \
  "$(is "$(grep -c -F LEGION_ENVOY_STACK_BIN "$temp/runtime.bazelrc" || true)" 0)"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-arm64 1
check "the ordinary run exits 0" "$(is "$status" 0)"
check "the ordinary run's environment holds the directory, for the tests that inherit it" \
  "$(is "$(grep '^stack ' <<<"$calls")" "stack LEGION_ENVOY_STACK_BIN=$temp/$stack_bin")"
check "the leg built the stack once in all, in prepare" "$(is "$(count "$calls" "build --config=ci //packages/envoy:envoy_stack_binaries")" 1)"

new_case "a failed build of the Envoy stack binaries fails prepare by name"
select_leg test-arm64 1 "[\"$smoke_role_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all STUB_FAILING_BUILD=//packages/envoy:envoy_stack_binaries
leg prepare test-arm64 1
check "exits 1" "$(is "$status" 1)"
check "names the build and the test that starts the stack" \
  "$(contains "$err" "building //packages/envoy:envoy_stack_binaries failed, so the tests that start them cannot run: $smoke_role_test")"
check "records no stack directory" "$(is "$(test -e "$temp/leg/envoy-stack" && echo yes || echo no)" no)"

new_case "prepare lays out Oh My Pi from Bazel's declared repository where the entry's env_inherit holds LEGION_TEST_OMP"
select_leg test-x86_64 1 "[\"//:pass_test\", \"$omp_test\"]" '[]' "$(with_omp test-x86_64)"
export STUB_INHERITS=$inherits_all
leg prepare test-x86_64 1
check "exits 0" "$(is "$status" 0)"
check "says why" "$(contains "$out" "laying out Oh My Pi from //bazel/tools:omp, since the part's env_inherit holds LEGION_TEST_OMP")"
check "builds the tool and its row once, asks for their files in one expression and the output base, and fetches nothing itself" \
  "$(is "$(grep -E '//bazel/tools:omp|output_base' <<<"$calls")" "build --config=ci //bazel/tools:omp //bazel/tools:omp_row
info --config=ci output_base
cquery --config=ci --output=files set(//bazel/tools:omp //bazel/tools:omp_row)")"
check "lays out the whole repository at a path that names the archive's sha256" \
  "$(is "$(test -x "$temp/$omp_dir/bin/omp" && test -f "$temp/$omp_dir/lib/asset.txt" && echo yes || echo no)" yes)"
check "records the variable and the binary" \
  "$(is "$(cat "$temp/leg/omp")" "LEGION_TEST_OMP=$temp/$omp_dir/bin/omp")"
leg service test-x86_64 1
check "the service step exits 0" "$(is "$status" 0)"
check "the frozen runtime.bazelrc does not hold the variable" \
  "$(is "$(grep -c -F LEGION_TEST_OMP "$temp/runtime.bazelrc" || true)" 0)"
export STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg ordinary test-x86_64 1
check "the ordinary run exits 0" "$(is "$status" 0)"
check "the ordinary run's environment holds the binary, for the tests that inherit it" \
  "$(is "$(grep '^omp ' <<<"$calls")" "omp LEGION_TEST_OMP=$temp/$omp_dir/bin/omp")"
check "the leg built the tool once in all, in prepare" "$(is "$(count "$calls" "build --config=ci //bazel/tools:omp")" 1)"

new_case "a test-arm64 or test-browser leg lays out no Oh My Pi, whose only Linux build is linux-x64, even where its env_inherit holds the variable"
for job in test-arm64 test-browser; do
  select_leg "$job" 1 "[\"$omp_test\"]" '[]' "$(with_omp "$job")"
  export STUB_INHERITS=$inherits_all
  rm -f "$temp/bazel.log"
  leg prepare "$job" 1
  check "$job: exits 0" "$(is "$status" 0)"
  check "$job: builds no tool" "$(is "$(count "$calls" "//bazel/tools:omp")" 0)"
  check "$job: records no Oh My Pi" "$(is "$(test -e "$temp/leg/omp" && echo yes || echo no)" no)"
done

new_case "an x86_64 part whose env_inherit lacks LEGION_TEST_OMP builds none, whatever its labels, and its ordinary run gets no variable"
# The gate is the entry's env_inherit, which targets.py writes from the tests and the rules their
# data reaches; a label alone, here the Oh My Pi reader's, decides nothing.
select_leg test-x86_64 1 "[\"//:pass_test\", \"$omp_test\"]" '[]' \
  '.legs["test-x86_64"]["1"].bun_checkout = true | .legs["test-x86_64"]["1"].env_inherit = ["HOME", "LEGION_TEST_OMPX"]'
export STUB_INHERITS=$inherits_all STUB_ORDINARY_BEP="$shapes/cold/bep.json"
leg prepare test-x86_64 1
check "exits 0" "$(is "$status" 0)"
check "builds no tool" "$(is "$(count "$calls" "//bazel/tools:omp")" 0)"
leg service test-x86_64 1
leg ordinary test-x86_64 1
check "the ordinary run's environment holds no LEGION_TEST_OMP" "$(is "$(grep '^omp ' <<<"$calls")" "omp LEGION_TEST_OMP=unset")"

new_case "a failed build of Oh My Pi fails prepare by name"
select_leg test-x86_64 1 "[\"$omp_test\"]" '[]' "$(with_omp test-x86_64)"
export STUB_INHERITS=$inherits_all STUB_FAILING_BUILD=//bazel/tools:omp
leg prepare test-x86_64 1
check "exits 1" "$(is "$status" 1)"
check "names the build and why the leg built it" \
  "$(contains "$err" "building //bazel/tools:omp failed, so the tests that run Oh My Pi cannot run (the part's env_inherit holds LEGION_TEST_OMP)")"
check "records no Oh My Pi" "$(is "$(test -e "$temp/leg/omp" && echo yes || echo no)" no)"

new_case "a repository row that names no sha256 fails prepare by name"
select_leg test-x86_64 1 "[\"$omp_test\"]" '[]' "$(with_omp test-x86_64)"
export STUB_INHERITS=$inherits_all STUB_OMP_REPO=omp_bad_row
leg prepare test-x86_64 1
check "exits 1" "$(is "$status" 1)"
check "names the row" "$(contains "$err" "external/omp_bad_row/ci_tools_row.txt names no sha256 of the Oh My Pi archive")"
check "records no Oh My Pi, and lays none out" \
  "$(is "$(test -e "$temp/leg/omp" && echo record) $(compgen -G "$temp/omp-*" > /dev/null && echo directory)" " ")"

new_case "prepare stamps the leg's runs where a target of the part links the contract order, leaving origin/main alone"
select_leg test-arm64 1 "[\"//:pass_test\", \"$merge_order_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "says which target it stamps for: the wrapper's inner" "$(has "$out" "  ${merge_order_test}_inner")"
check "asks git nothing, so fetches nothing: the leg's history step fetched HEAD's history" \
  "$(is "$git_calls" "")"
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
  "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc test --config=ci $fast_flags $lost_flags --build_event_json_file=$temp/leg/ordinary/bep.json --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --target_pattern_file=$temp/ci-targets/parts/test-arm64-1.txt")"

new_case "a part without targets that link the contract order writes no stamp"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "asks git nothing, so fetches nothing: the leg's history step fetched HEAD's history" \
  "$(is "$git_calls" "")"
check "runs no test in prepare" "$(is "$(grep -c '^test ' <<<"$calls" || true)" 0)"
check "writes no stamp option or record, since the target links no contract order" \
  "$(is "$(test -e "$temp/runtime.bazelrc.d/stamp.bazelrc" && echo option) $(test -e "$temp/leg/stamp" && echo record)" " ")"

new_case "a part with mixed targets stamps only the target that links the contract order"
select_leg test-arm64 1 "[\"//:pass_test\", \"$merge_order_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "asks git nothing" "$(is "$git_calls" "")"
check "stamps for the target that links the order alone" "$(is "$(cat "$temp/leg/stamp")" "${merge_order_test}_inner")"

new_case "prepare needs no host PostgreSQL client for api_test, which declares the postgresql tool"
select_leg test-arm64 1 "[\"//:pass_test\", \"$api_pg_tools_test\"]" '[]' '.legs["test-arm64"]["1"].bun_checkout = true'
export STUB_INHERITS=$inherits_all
leg prepare test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "does not install a host client" "$(is "$script_calls" "")"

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

new_case "restores names go-envoy-infra for a part that holds one of the entry's two host-go readers"
select_leg test-x86_64 1 '["//:pass_test", "//packages/envoy/infra/host:host_pulumilive_test"]' '[]' '.route = "group"'
GITHUB_OUTPUT="$temp/output" leg restores test-x86_64 1
check "exits 0" "$(is "$status" 0)"
check "writes go-envoy-infra=true for host_pulumilive_test, whose SDK consumer build reads it" \
  "$(has "$(cat "$temp/output")" "go-envoy-infra=true")"
check "writes empty=false, so the leg sets up" "$(has "$(cat "$temp/output")" "empty=false")"
check "runs no Bazel command" "$(is "$calls" "")"
select_leg test-arm64 2 '["//packages/envoy/infra:go_vet_darwin"]' '[]' '.route = "group"'
GITHUB_OUTPUT="$temp/output-arm" leg restores test-arm64 2
check "  and for the infra module's darwin vet" "$(has "$(cat "$temp/output-arm")" "go-envoy-infra=true")"

# Every other test of the infra module reads nothing of the entry: a Bazel go_test, a test on the
# declared Go SDK (go_vet_live) or on a provider Bazel built (plugin_schema), or a host-go build of
# the envoy module's commands, which go-envoy-test serves (core_natslive_test).
new_case "restores writes go-envoy-infra=false for a part with no host-go reader of the entry"
select_leg test-arm64 1 '["//:pass_test", "//packages/envoy/infrastructure:fake_test", "//packages/envoy:infra_test", "//packages/envoy/infra:go_vet_live", "//packages/envoy/infra:plugin_schema", "//packages/envoy/infra/core:core_natslive_test", "//packages/envoy/infra/gcp:gcp_test", "//packages/envoy/infra/host:host_test", "//packages/envoy/infra:go_vet_darwin_extra", "//packages/envoy/infra/host:host_pulumilive_test_inner"]' '[]' '.route = "group"'
GITHUB_OUTPUT="$temp/output" leg restores test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "writes go-envoy-infra=false, for other infra tests and near names alike" \
  "$(has "$(cat "$temp/output")" "go-envoy-infra=false")"
check "writes no go-envoy-infra=true" "$(is "$(has "$(cat "$temp/output")" "go-envoy-infra=true")" false)"

new_case "restores writes empty=true, host-go=false and go-envoy-infra=false for a validated empty part"
select_leg test-arm64 1 '[]' '[]' '.route = "group"'
GITHUB_OUTPUT="$temp/output" leg restores test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "writes empty=true, which every restore, install and setup step of ci.yaml's legs skips on" \
  "$(has "$(cat "$temp/output")" "empty=true")"
check "writes no empty=false" "$(is "$(has "$(cat "$temp/output")" "empty=false")" false)"
check "writes host-go=false" "$(has "$(cat "$temp/output")" "host-go=false")"
check "writes go-envoy-infra=false" "$(has "$(cat "$temp/output")" "go-envoy-infra=false")"
check "writes go-envoy-darwin-vet=false" "$(has "$(cat "$temp/output")" "go-envoy-darwin-vet=false")"
check "says the leg skips its setup" "$(contains "$out" "an empty part, so the leg skips its restores, installs and setup")"
check "runs no Bazel command" "$(is "$calls" "")"

new_case "restores names go-envoy-darwin-vet for a part that holds the envoy module's darwin vet"
select_leg test-x86_64 1 '["//:pass_test", "//packages/envoy:go_vet_darwin"]' '[]' '.route = "group"'
GITHUB_OUTPUT="$temp/output" leg restores test-x86_64 1
check "exits 0" "$(is "$status" 0)"
check "writes go-envoy-darwin-vet=true" "$(has "$(cat "$temp/output")" "go-envoy-darwin-vet=true")"
check "writes go-envoy-infra=false, as the vet reads no go-envoy-infra" \
  "$(has "$(cat "$temp/output")" "go-envoy-infra=false")"
check "says so" "$(contains "$out" "go-envoy-darwin-vet=true")"
check "runs no Bazel command" "$(is "$calls" "")"

new_case "restores writes go-envoy-darwin-vet=false for the other darwin vets and a near name"
select_leg test-arm64 1 '["//packages/envoy/infra:go_vet_darwin", "//packages/daemon:go_vet_darwin", "//packages/envoy:go_vet_darwin_extra"]' '[]' '.route = "group"'
GITHUB_OUTPUT="$temp/output" leg restores test-arm64 1
check "exits 0" "$(is "$status" 0)"
check "writes go-envoy-darwin-vet=false" "$(has "$(cat "$temp/output")" "go-envoy-darwin-vet=false")"
check "writes no go-envoy-darwin-vet=true" "$(is "$(has "$(cat "$temp/output")" "go-envoy-darwin-vet=true")" false)"
check "writes go-envoy-infra=true for the infra module's vet" "$(has "$(cat "$temp/output")" "go-envoy-infra=true")"

# The host Go caches serve external tests alone, which a pull request's ordinary run filters out or
# targets.py leaves out (fast_only), so its legs restore none of them, the host-go readers' own
# entries included.
new_case "restores writes host-go=true on every route but pull_request, for a part that holds a label"
for route in group full named release; do
  select_leg test-arm64 1 '["//:pass_test"]' '[]' ".route = \"$route\""
  GITHUB_OUTPUT="$temp/output-$route" leg restores test-arm64 1
  check "$route: exits 0" "$(is "$status" 0)"
  check "$route: writes host-go=true" "$(has "$(cat "$temp/output-$route")" "host-go=true")"
  check "$route: says so" "$(contains "$out" "empty=false host-go=true go-envoy-infra")"
done
select_leg test-x86_64 1 '["//:pass_test", "//packages/envoy/infra/host:host_pulumilive_test", "//packages/envoy:go_vet_darwin"]'
GITHUB_OUTPUT="$temp/output-pr" leg restores test-x86_64 1
check "pull_request: exits 0" "$(is "$status" 0)"
check "pull_request: writes empty=false, so the leg sets up" "$(has "$(cat "$temp/output-pr")" "empty=false")"
check "pull_request: writes host-go=false" "$(has "$(cat "$temp/output-pr")" "host-go=false")"
check "pull_request: writes no host-go=true" "$(is "$(has "$(cat "$temp/output-pr")" "host-go=true")" false)"
check "pull_request: writes go-envoy-infra=false for host_pulumilive_test, which the run filters out" \
  "$(has "$(cat "$temp/output-pr")" "go-envoy-infra=false")"
check "pull_request: writes go-envoy-darwin-vet=false for the darwin vet, which the run filters out" \
  "$(has "$(cat "$temp/output-pr")" "go-envoy-darwin-vet=false")"
check "pull_request: says so" "$(contains "$out" "empty=false host-go=false go-envoy-infra=false go-envoy-darwin-vet=false")"
select_leg test-arm64 1 '[]' '[]' '.route = "group" | .legs["test-arm64"]["1"].docker = true'
GITHUB_OUTPUT="$temp/output-canary" leg restores test-arm64 1
check "the canary's empty part on group: writes empty=false, so the leg sets up" "$(has "$(cat "$temp/output-canary")" "empty=false")"
check "  and host-go=false, as it runs no test of a part" "$(has "$(cat "$temp/output-canary")" "host-go=false")"
# The controls: a copy whose restores reads no route writes host-go=true on a pull request, and a
# copy that never sets them drops the restores on the group route, where external tests run.
select_leg test-arm64 1 '["//:pass_test"]'
broken_root host-go-route 'if [ "${#labels[@]}" -gt 0 ] && ! fast_only; then' 'if [ "${#labels[@]}" -gt 0 ]; then'
saved_root=$root root=$broken
GITHUB_OUTPUT="$temp/output-control-route" leg restores test-arm64 1
root=$saved_root
check "control host-go-route: the pull request's leg writes host-go=true" "$(has "$(cat "$temp/output-control-route")" "host-go=true")"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.route = "group"'
broken_root host-go-never $'    whole=true\n' $'    whole=false\n'
saved_root=$root root=$broken
GITHUB_OUTPUT="$temp/output-control-never" leg restores test-arm64 1
root=$saved_root
check "control host-go-never: the group leg writes host-go=false" "$(has "$(cat "$temp/output-control-never")" "host-go=false")"
check "  and no host-go=true, so the group run's restores would not run" \
  "$(is "$(has "$(cat "$temp/output-control-never")" "host-go=true")" false)"

# targets.py writes each job's legs 1 to the count its selection needs, and the job's matrix is
# those numbers: restores, the leg's first step after the download, accepts each and refuses
# any other.
new_case "restores accepts the leg numbers the manifest gives and refuses one it does not"
select_leg test-x86_64 1 '["//:pass_test"]' '[]' \
  '.legs["test-x86_64"] |= {"1": .["1"], "2": (.["1"] | .labels = ["//:reports_test"])}'
printf '//:reports_test\n' > "$temp/ci-targets/parts/test-x86_64-2.txt"
for number in 1 2; do
  GITHUB_OUTPUT="$temp/output-$number" leg restores test-x86_64 "$number"
  check "leg $number of two exits 0" "$(is "$status" 0)"
  check "leg $number of two writes empty=false" "$(has "$(cat "$temp/output-$number")" "empty=false")"
done
GITHUB_OUTPUT="$temp/output-3" leg restores test-x86_64 3
check "leg 3 of two exits 1" "$(is "$status" 1)"
check "names the leg the manifest does not hold" "$(contains "$err" "no entry for test-x86_64 leg 3 in the selection manifest")"
check "writes no output for it" "$(is "$(test -e "$temp/output-3" && echo yes || echo no)" no)"
leg validate test-x86_64 3
check "validate refuses it too" "$(is "$status" 1)"

new_case "restores names whether this part needs earlier Dispatch builds"
select_leg test-x86_64 1 '["//packages/dispatch:e2e_multiprocess"]' '[]' '.legs["test-x86_64"]["1"].dispatch_build_cache = true'
GITHUB_OUTPUT="$temp/build-output" leg restores test-x86_64 1
check "an inheritor needs the restore" "$(has "$(cat "$temp/build-output")" "dispatch-build-cache=true")"
select_leg test-x86_64 1 '["//:pass_test"]'
GITHUB_OUTPUT="$temp/no-build-output" leg restores test-x86_64 1
check "a part without inheritors skips it" "$(has "$(cat "$temp/no-build-output")" "dispatch-build-cache=false")"

new_case "restores writes each variable tool true only where a test of the part declares its variable"
select_leg test-x86_64 1 '["//packages/daemon/internal/runtime/sandbox:sandbox_test"]' '[]' \
  '.legs["test-x86_64"]["1"].env_inherit = ["HOME", "LEGION_TEST_OMP", "LEGION_TEST_UV"]'
GITHUB_OUTPUT="$temp/output" leg restores test-x86_64 1
check "exits 0" "$(is "$status" 0)"
check "writes uv=true for the declared LEGION_TEST_UV, and docker-plugin=false for the variable no test declares" \
  "$(is "$(grep -E '^(uv|docker-plugin)=' "$temp/output")" "uv=true
docker-plugin=false")"
check "says so" "$(contains "$out" "uv=true docker-plugin=false")"
check "runs no Bazel command" "$(is "$calls" "")"
select_leg test-x86_64 1 '["//packages/envoy/infra/host:host_pulumilive_test"]' '[]' \
  '.legs["test-x86_64"]["1"].env_inherit = ["ENVOY_INFRA_DOCKER_PLUGIN"]'
GITHUB_OUTPUT="$temp/output-plugin" leg restores test-x86_64 1
check "writes docker-plugin=true where ENVOY_INFRA_DOCKER_PLUGIN is declared, and uv=false" \
  "$(is "$(grep -E '^(uv|docker-plugin)=' "$temp/output-plugin")" "uv=false
docker-plugin=true")"
select_leg test-arm64 1 '["//packages/claude-envoy:bun_test_alone"]' '[]' \
  '.legs["test-arm64"]["1"].env_inherit = ["LEGION_TEST_CLAUDE", "LEGION_TEST_CODEX"]'
GITHUB_OUTPUT="$temp/output-arm" leg restores test-arm64 1
check "writes no output for Claude Code or Codex, which no leg installs, whatever the part declares" \
  "$(is "$(grep -c -E '^(claude|codex)=' "$temp/output-arm" || true)" 0)"
select_leg test-x86_64 1 '["//:pass_test"]' '[]' \
  '.legs["test-x86_64"]["1"].env_inherit = ["LEGION_TEST_UVX", "XENVOY_INFRA_DOCKER_PLUGIN"]'
GITHUB_OUTPUT="$temp/output-near" leg restores test-x86_64 1
check "a variable whose name only holds a tool's variable installs nothing" \
  "$(is "$(grep -c '=true$' "$temp/output-near" || true)" 0)"
select_leg test-x86_64 1 '[]'
GITHUB_OUTPUT="$temp/output-empty" leg restores test-x86_64 1
check "an empty part installs none of them" \
  "$(is "$(grep -E '^(uv|docker-plugin)=' "$temp/output-empty" | tr '\n' ' ')" "uv=false docker-plugin=false ")"

new_case "a malformed env_inherit fact is refused"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].env_inherit = "LEGION_TEST_UV"'
refused "a string for env_inherit" "malformed entry for test-arm64 leg 1 in the selection manifest"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"] |= del(.env_inherit)'
refused "no env_inherit" "malformed entry for test-arm64 leg 1 in the selection manifest"

new_case "a malformed Dispatch build cache fact is refused"
select_leg test-arm64 1 '["//:pass_test"]' '[]' '.legs["test-arm64"]["1"].dispatch_build_cache = "yes"'
refused "a string for dispatch_build_cache" "malformed entry for test-arm64 leg 1 in the selection manifest"

new_case "restores names whether this part runs a requires-docker test"
select_leg test-arm64 1 '["//packages/envoy/internal/testpg:testpg_test"]' '[]' '.legs["test-arm64"]["1"].docker = true'
GITHUB_OUTPUT="$temp/docker-output" leg restores test-arm64 1
check "a part with one starts the test Docker" "$(has "$(cat "$temp/docker-output")" "docker=true")"
select_leg test-arm64 1 '["//:pass_test"]'
GITHUB_OUTPUT="$temp/no-docker-output" leg restores test-arm64 1
check "a part without one starts none" "$(has "$(cat "$temp/no-docker-output")" "docker=false")"
select_leg test-arm64 1 '["//:pass_test"]' '[]' 'del(.legs["test-arm64"]["1"].docker)'
refused "an entry without the docker fact" "malformed entry for test-arm64 leg 1 in the selection manifest"

# targets.py gives the test Docker's canary, a ci-step test in no part, to its class's one empty
# leg where a change reaches the canary and the class selects nothing else: that leg sets up and
# runs the canary's step, and its own steps then pass its empty part.
new_case "an empty part whose entry says docker sets up for the canary, then passes as a validated empty part"
select_leg test-arm64 1 '[]' '[]' '.legs["test-arm64"]["1"].docker = true'
GITHUB_OUTPUT="$temp/output" leg restores test-arm64 1
check "restores exits 0" "$(is "$status" 0)"
check "writes empty=false, so the leg sets up and runs the canary's step" "$(has "$(cat "$temp/output")" "empty=false")"
check "writes no empty=true" "$(is "$(has "$(cat "$temp/output")" "empty=true")" false)"
check "writes docker=true" "$(has "$(cat "$temp/output")" "docker=true")"
check "says the leg sets up for the canary" \
  "$(contains "$out" "an empty part whose entry says docker, so the leg sets up and runs the test Docker's canary (empty=false)")"
leg validate test-arm64 1
check "validate exits 0" "$(is "$status" 0)"
check "leg/empty-part holds the manifest's SHA-256" "$(is "$(cat "$temp/leg/empty-part")" "$(manifest_sha)")"
for step in prepare service ordinary; do
  leg "$step" test-arm64 1
  check "$step exits 0" "$(is "$status" 0)"
  check "$step runs nothing" "$(contains "$out" "a validated empty part, so $step runs nothing")"
done
leg verdict test-arm64 1
check "verdict exits 0" "$(is "$status" 0)"
check "verdict passes it as a validated empty part" "$(contains "$out" "PASS, a validated empty part")"
check "no step of the script ran Bazel" "$(is "$calls" "")"

# ------------------------------------------------------------------------- the failed targets

new_case "failed-targets runs leg-failed-targets.sh: each label the verdict did not pass, and the tools, queried for merge-bot-check"
event=merge_group ref=refs/heads/gh-readonly-queue/main/pr-1-abc
select_leg test-arm64 3 '["//a:a_test", "//b:b_test"]'
mkdir -p "$temp/leg/ordinary"
printf '%s\n' '{"outcome":"FAIL","complete":true,"reasons":[],"targets":[{"label":"//a:a_test","outcome":"PASS","complete":true,"reasons":[]},{"label":"//b:b_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"]}]}' \
  > "$temp/leg/ordinary/verdict.json"
printf '%s\n' '{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":["//tools/x:x"]}' > "$temp/ci-targets/ci-executed.json"
leg failed-targets test-arm64 3
check "exits 0" "$(is "$status" 0)"
check "queries the failed label's inputs" \
  "$(is "$([[ $calls == *'query let t = "//b:b_test" in kind("source file", deps($t)) + buildfiles(deps($t))'* ]] && echo yes)" yes)"
check "queries no label that passed" "$(is "$([[ $calls == *'"//a:a_test"'* ]] && echo yes || echo no)" no)"
check "queries the tools ci.yaml executes" "$(is "$([[ $calls == *'let t = set("//tools/x:x") in'* ]] && echo yes)" yes)"
check "the query file names its label first" "$(is "$(head -n 1 "$temp/leg-failed-work/inputs/1.txt")" "//b:b_test")"
check "queries the failed targets' own tags and local attribute" \
  "$(is "$([[ $calls == *'query set("//b:b_test")'* && $calls == *'--output=streamed_jsonproto '*'--proto:output_rule_attrs=tags,local'* ]] && echo yes)" yes)"
check "runs merge-bot-check failed-targets on the verdict" \
  "$(is "$([[ $calls == *"run --config=ci //packages/envoy/cmd/merge-bot-check -- failed-targets --verdict $temp/leg/ordinary/verdict.json"* ]] && echo yes)" yes)"
check "builds it from base.txt's commit, in a worktree of its own" \
  "$(contains "$git_calls" "^worktree add --quiet --detach $temp/base-tool\.[A-Za-z0-9]*/base $base_sha\$")"
check "runs it there" "$(contains "$calls" "^run //packages/envoy/cmd/merge-bot-check in $temp/base-tool\.[A-Za-z0-9]*/base\$")"
check "on the files of the checkout under test" "$(is "$([[ $calls == *"--workspace $root --out"* ]] && echo yes)" yes)"
check "with the rules it read" "$(is "$([[ $calls == *"--rules $temp/leg-failed-work/rules.jsonl"* ]] && echo yes)" yes)"
check "with the out-of-memory counts the ordinary run recorded" \
  "$(is "$([[ $calls == *"--oom-kills $temp/leg/ordinary/oom-kills.json"* ]] && echo yes)" yes)"
check "into the file the step uploads" "$(is "$(test -s "$temp/leg-failed/failed-targets.json" && echo yes)" yes)"
check "then expunges the worktree's output base" "$(has "$calls" "--bazelrc=$temp/runtime.bazelrc clean --expunge")"
check "and removes the worktree" "$(contains "$git_calls" "^worktree remove --force $temp/base-tool\.[A-Za-z0-9]*/base\$")"
check "  which is gone" "$(is "$(compgen -G "$temp/base-tool.*" || true)" "")"
rm "$temp/leg/ordinary/verdict.json"
leg failed-targets test-arm64 3
check "no verdict fails" "$(is "$status" 1)"
check "naming it" "$(contains "$err" "no verdict names this leg's failed targets")"

# Staging run 51114548132: a member's change broke the compile of packages/envoy/internal/bus, which
# merge-bot-check depends on, so a merge-bot-check built from the tree under test could not be built
# to write the file, and the bot had no cause. Built from the change base, it writes the file.
new_case "failed-targets writes the file of a group whose tree does not compile, since merge-bot-check is built from the base"
event=merge_group ref=refs/heads/gh-readonly-queue/main/pr-1-abc
select_leg test-arm64 3 '["//packages/dispatch:e2e_webkit_alone"]'
mkdir -p "$temp/leg/ordinary"
printf '%s\n' '{"outcome":"FAIL","complete":true,"reasons":[],"targets":[{"label":"//packages/dispatch:e2e_webkit_alone","outcome":"FAIL","complete":true,"reasons":[],"status":"FAILED_TO_BUILD","failure":{"class":"spawn.NON_ZERO_EXIT","log":"packages/envoy/internal/bus/nats.go:4017:9: undefined: envelopeMsgID","exit":1}}]}' \
  > "$temp/leg/ordinary/verdict.json"
printf '%s\n' '{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":[]}' > "$temp/ci-targets/ci-executed.json"
export STUB_UNBUILDABLE=$root
leg failed-targets test-arm64 3
check "exits 0" "$(is "$status" 0)"
check "writes the file the step uploads" "$(is "$(test -s "$temp/leg-failed/failed-targets.json" && echo yes)" yes)"
check "builds merge-bot-check in the base's worktree" \
  "$(contains "$calls" "^run //packages/envoy/cmd/merge-bot-check in $temp/base-tool\.[A-Za-z0-9]*/base\$")"
check "  and not in the tree under test" "$(is "$(has "$calls" "run //packages/envoy/cmd/merge-bot-check in $root")" false)"

new_case "failed-targets outside Actions with no change base builds merge-bot-check from the checkout"
event=merge_group ref=refs/heads/gh-readonly-queue/main/pr-1-abc
actions=false
select_leg test-arm64 3 '["//b:b_test"]'
printf 'CI_COMPARISON_KIND=none\n' > "$temp/ci-targets/base.txt"
mkdir -p "$temp/leg/ordinary"
printf '%s\n' '{"outcome":"FAIL","complete":true,"reasons":[],"targets":[{"label":"//b:b_test","outcome":"FAIL","complete":true,"reasons":["TestSummary reports FAILED"]}]}' \
  > "$temp/leg/ordinary/verdict.json"
printf '%s\n' '{"Files":[".github/workflows/ci.yaml"],"Data":[],"Tools":[]}' > "$temp/ci-targets/ci-executed.json"
leg failed-targets test-arm64 3
check "exits 0" "$(is "$status" 0)"
check "says why" "$(contains "$err" "no change base (CI_COMPARISON_KIND=none), so it is built from the checkout")"
check "runs merge-bot-check in the checkout" "$(has "$calls" "run //packages/envoy/cmd/merge-bot-check in $root")"
check "  under the frozen rc" \
  "$(is "$([[ $calls == *"--bazelrc=$temp/runtime.bazelrc run --config=ci //packages/envoy/cmd/merge-bot-check -- failed-targets"* ]] && echo yes)" yes)"
check "makes no worktree" "$(is "$(count "$git_calls" "worktree")" 0)"

new_case "base-tool.sh with neither a change base nor the no-base fact fails by name, and builds nothing"
select_leg test-arm64 3 '["//b:b_test"]'
status=0
env -u LEGION_BASE_SHA -u CI_COMPARISON_KIND RUNNER_TEMP="$temp" PATH="$work/bin:$PATH" STUB_LOG="$temp/bazel.log" \
  STUB_GIT_LOG="$temp/git.log" bash "$root/.github/scripts/base-tool.sh" "$temp/runtime.bazelrc" //x:x > /dev/null 2> "$work/err" ||
  status=$?
check "exits 1" "$(is "$status" 1)"
check "names the missing base" "$(contains "$(< "$work/err")" "no change base to build it from: LEGION_BASE_SHA is \"\"")"
check "runs no Bazel and no git" "$(is "$(test -e "$temp/bazel.log" && echo bazel)$(test -e "$temp/git.log" && echo git)" "")"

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
check "names the usage" "$(contains "$err" "usage: ci-leg.sh restores|validate|prepare|service|ordinary|daily|verdict|failed-targets <job> <leg>")"

summary "ci-leg.sh validates the selection, freezes runtime.bazelrc, runs the leg and reads its verdict"
