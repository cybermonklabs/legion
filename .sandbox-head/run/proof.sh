#!/usr/bin/env bash
set -uo pipefail
R=${RUNNER_TEMP:?RUNNER_TEMP must name the native job temporary directory}/sandbox-head/out
T=$RUNNER_TEMP/sandbox-head/cache
S=${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must be the pinned subject checkout}
P=$RUNNER_TEMP/sandbox-head-route/.sandbox-head/run
checkout=7408977e74e13f28dd4d0a91dcbd344fe0127979
labels=(//packages/daemon/internal/runtime/sandbox:sandbox_test //packages/daemon/internal/runtime/sandbox:sandbox_test_shard_2 //packages/daemon/internal/runtime/sandbox:sandbox_test_shard_3 //packages/daemon/internal/runtime/sandbox:sandbox_test_shard_4)
overall=0
bazel_ready=0
source_arm=
mkdir -p "$R/E" "$T" || exit $?
cd "$S" || exit $?
export LEGION_BASE_SHA=$checkout PYTHONDONTWRITEBYTECODE=1

remember() {
  if [ "$overall" -eq 0 ] && [ "$1" -ne 0 ]; then overall=$1; fi
}

run() {
  local stage=$1 rc
  shift
  printf '%q ' "$@" > "$R/$stage.command" || return $?
  printf '\n' >> "$R/$stage.command" || return $?
  "$@" > "$R/$stage.stdout" 2> "$R/$stage.stderr"
  rc=$?
  printf '%s\n' "$rc" > "$R/$stage.exit"
  printf '%s\t%s\n' "$stage" "$rc" >> "$R/statuses.tsv"
  return "$rc"
}

finish() {
  local rc=$? keep_rc
  trap - EXIT
  remember "$rc"
  if [ -n "$source_arm" ]; then
    run final-source-clean git diff --exit-code
    remember "$?"
    run final-source-tree git write-tree
    remember "$?"
    run final-tree-identity python3 "$P/route_record.py" check-tree "$source_arm" "$R/final-source-tree.stdout"
    remember "$?"
    run final-source-head git rev-parse HEAD
    remember "$?"
    run final-head-identity python3 "$P/route_record.py" check-head "$R/final-source-head.stdout"
    remember "$?"
  fi
  if [ "$bazel_ready" -eq 1 ]; then
    run cache-access bash .github/actions/setup-bazel/remote-cache.sh capture
    remember "$?"
    run cache-state-final python3 "$P/route_record.py" cache-state "$R" after
    remember "$?"
    run shutdown "$T/bazel" "${startup[@]}" shutdown
    remember "$?"
  fi
  printf '%s\n' "$overall" > "$R/exit"
  python3 "$P/payload.py" manifest "$R"
  keep_rc=$?; remember "$keep_rc"
  if [ "$keep_rc" -ne 0 ]; then printf '%s\n' "$overall" > "$R/exit"; fi
  exit "$overall"
}
trap finish EXIT

set_source() {
  run "$1/reset" git reset --hard --quiet "$checkout" || return $?
  run "$1/tree" git write-tree || return $?
  run "$1/tree-identity" python3 "$P/route_record.py" check-tree "$1" "$R/$1/tree.stdout" || return $?
  source_arm=$1
}

run verify-run python3 "$P/route_record.py" verify-run "$P" || exit $?
run retain-inputs python3 "$P/route_record.py" retain-inputs "$P" "$R/prepared" || exit $?
run source-head git rev-parse HEAD || exit $?
run head-identity python3 "$P/route_record.py" check-head "$R/source-head.stdout" || exit $?
run source-clean git diff --exit-code HEAD -- || exit $?
run untracked git ls-files --others --exclude-standard || exit $?
run untracked-gate test ! -s "$R/untracked.stdout" || exit $?
set_source E || exit $?
run source-declarations git grep -n -E '^func (Test|Fuzz|Example)[[:alnum:]_]*\(' -- 'packages/daemon/internal/runtime/sandbox/*_test.go' || exit $?
run route-prerequisites python3 - <<'PY'
import json, os, pathlib, platform, subprocess
if platform.system() != 'Linux' or platform.machine() != 'x86_64':
    raise SystemExit('The run requires native Linux x86_64.')
for name in ('LEGION_DEADLINE_END', 'LEGION_DEADLINE_BUDGET', 'TESTBRIDGE_TEST_ONLY', 'TEST_TOTAL_SHARDS', 'TEST_SHARD_INDEX', 'GOMAXPROCS'):
    if os.environ.get(name):
        raise SystemExit('Unexpected inherited action setting: ' + name)
mount = pathlib.Path('/mnt/legion-bazel-sandbox')
if not mount.is_dir() or not os.path.ismount(mount) or not os.access(mount, os.W_OK):
    raise SystemExit('The native setup must supply the dedicated writable sandbox tmpfs.')
probe = subprocess.run(['findmnt', '-n', '-o', 'FSTYPE', '--target', str(mount)], text=True, capture_output=True)
if probe.returncode or probe.stdout.strip() != 'tmpfs' or mount.stat().st_dev == pathlib.Path('/dev/shm').stat().st_dev:
    raise SystemExit('The sandbox mount must be a tmpfs distinct from /dev/shm.')
subprocess.run(['unshare', '--user', '--map-root-user', 'true'], check=True)
print(json.dumps({'kernel': platform.release(), 'machine': platform.machine(), 'affinity': sorted(os.sched_getaffinity(0)), 'meminfo': pathlib.Path('/proc/meminfo').read_text(), 'gomaxprocs_override': None, 'sandbox_mount': str(mount), 'environment': {name: os.environ.get(name) for name in ('GITHUB_SHA', 'GITHUB_REF', 'GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT', 'GITHUB_EVENT_NAME', 'RUNNER_OS', 'RUNNER_ARCH', 'RUNNER_NAME', 'CI', 'LEGION_BASE_SHA', 'GOTOOLCHAIN', 'GOROOT', 'GOCACHE', 'GOMODCACHE')}}, indent=2))
for name in ('/proc/self/cgroup', '/sys/fs/cgroup/cpu.max', '/sys/fs/cgroup/memory.max'):
    path = pathlib.Path(name)
    print(name + ':\n' + (path.read_text() if path.exists() else 'unavailable'))
PY
rc=$?; [ "$rc" -eq 0 ] || exit "$rc"
run sandbox-policy bash .github/actions/setup-bazel/sandbox-rc.sh || exit $?
run sandbox-policy-copy cp "$R/sandbox-policy.stdout" "$T/sandbox.bazelrc" || exit $?
startup=(--output_user_root="$T/bazel-root" --host_jvm_args=-Xmx4g --bazelrc="$T/sandbox.bazelrc")
run ci-tools source .github/scripts/ci-tools.sh || exit $?
run bazel-download ci_tools_fetch bazel "$T/bazel" || exit $?
run bazel-executable chmod +x "$T/bazel" || exit $?
bazel_ready=1
run bun bun install --frozen-lockfile --ignore-scripts || exit $?
run cache-state python3 "$P/route_record.py" cache-state "$R" before || exit $?
common=(--config=ci --jobs=64 '--local_resources=memory=HOST_RAM*0.5')
package=//packages/daemon/internal/runtime/sandbox
inner_query="filter('$package:sandbox_test_inner$', deps(set(${labels[*]})))"

arm_labels() {
  targets=("${labels[@]}")
  support=("${labels[@]/%/_run}")
  if [ "$1" = F ]; then
    targets+=("$package:sandbox_postgres_test")
    support=("$package:sandbox_postgres_test_run" "$package:sandbox_postgres_test_service")
  fi
}

declare_arm() {
  arm_labels "$1"
  run "$1/source-contract" cp packages/daemon/internal/runtime/sandbox/BUILD.bazel packages/daemon/internal/runtime/sandbox/main_test.go packages/daemon/internal/runtime/sandbox/memory-guard-kill-retry.json "$R/$1/" || return $?
  run "$1/declarations" "$T/bazel" "${startup[@]}" query --output=streamed_jsonproto --noproto:locations --proto:rule_inputs_and_outputs --proto:flatten_selects --proto:output_rule_attrs=size,timeout,deadline,args,data,service,test,services,env,srcs,race,gotags,tags,shard_count,flaky,cases,refuse_test_env "set(${targets[*]} ${support[*]} $package:sandbox_test_inner $package:memory_guard_kill_retry_check)" || return $?
  run "$1/validate-route" python3 "$P/payload.py" validate-route "$R/$1/declarations.stdout" "$1"
}

test_arm() {
  local native_exit keep_rc label
  arm_labels "$1"
  run "$1/test" timeout --kill-after=60 1200 "$T/bazel" "${startup[@]}" test "${common[@]}" --nocache_test_results --flaky_test_attempts=1 --runs_per_test=1 --remote_download_minimal --skip_incompatible_explicit_targets --build_tests_only --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200 --build_metadata=CHECKOUT_SHA="$checkout" --build_metadata=ARM="$1" --build_event_json_file="$R/$1/bep.json" --execution_log_compact_file="$R/$1/test-exec.binpb.zst" --nobuild_event_json_file_path_conversion "${targets[@]}" < /dev/null
  native_exit=$?; remember "$native_exit"
  run "$1/retain" python3 "$P/payload.py" retain "$R/$1" "$logs_root" "$native_exit" "$1"
  keep_rc=$?; remember "$keep_rc"
  printf '%s\n' "$keep_rc" > "$R/$1/observation.exit"
  run "$1/keep-raw" mkdir -p "$R/$1/testlogs-raw"
  remember "$?"
  for label in "${targets[@]}"; do
    label=${label#//}
    [ -e "$logs_root/${label/://}" ] || continue
    run "$1/move-${label##*:}" mv -- "$logs_root/${label/://}" "$R/$1/testlogs-raw/"
    remember "$?"
  done
}

declare_arm E || exit $?
run build "$T/bazel" "${startup[@]}" build "${common[@]}" --experimental_ui_max_stdouterr_bytes=-1 --build_metadata=CHECKOUT_SHA="$checkout" --build_event_json_file="$R/build.json" --nobuild_event_json_file_path_conversion "${labels[@]}" < /dev/null
remember "$?"
cat "$R/build.stdout" "$R/build.stderr" > "$R/build.log" || remember "$?"
run build-gate python3 "$P/preflight.py" check-build "$R"
remember "$?"
[ "$overall" -eq 0 ] || exit "$overall"
run executable-files "$T/bazel" "${startup[@]}" cquery "${common[@]}" --output=files "$inner_query" || exit $?
run execution-root "$T/bazel" "${startup[@]}" info "${common[@]}" execution_root || exit $?
run executable-identity python3 "$P/preflight.py" identify "$R" "$(< "$R/execution-root.stdout")" "$R/executable-files.stdout" || exit $?
run testlogs-root "$T/bazel" "${startup[@]}" info --config=ci bazel-testlogs || exit $?
run output-base "$T/bazel" "${startup[@]}" info output_base || exit $?
logs_root=$(< "$R/testlogs-root.stdout")
[ -n "$logs_root" ] || exit 70

test_arm E
exit "$overall"
