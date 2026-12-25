#!/usr/bin/env bash
set -euo pipefail
: "${GITHUB_ACTIONS:?Run only in the later authorized GitHub job}"
[[ $GITHUB_ACTIONS == true ]]
: "${REPAIRED_HEAD:?Set the approved full repaired commit}"
: "${REGISTRY_BASE_SHA:?Set the approved comparison base}"
: "${LEGION_BASE_SNAPSHOTS:?Stage the approved comparison snapshots}"
: "${RESOURCE_OUT:?Set a new writable absolute artifact directory}"
[[ $RESOURCE_OUT == /* ]]
RESOURCE_OUT=$(readlink -m "$RESOURCE_OUT")
case $RESOURCE_OUT in /tmp|/tmp/*) printf 'RESOURCE_OUT must be outside sandbox-private /tmp.\n' >&2; exit 2 ;; esac
[[ $REPAIRED_HEAD == 9aa625b6c96cfc5e0fd6d6d4f5a149c4c7f84fa1 ]]
[[ $REGISTRY_BASE_SHA =~ ^[0-9a-f]{40}$ ]]
[[ $(git rev-parse HEAD) == "$REPAIRED_HEAD" ]]
[[ -z $(git status --porcelain) ]]
[[ $(git merge-base HEAD origin/main) == "$REGISTRY_BASE_SHA" ]]
[[ -d $LEGION_BASE_SNAPSHOTS && ! -e $RESOURCE_OUT ]]
mkdir -p "$RESOURCE_OUT"
script_dir=$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")
for file in registry-route.sh registry-evidence.py fill-evidence.py fill-observer.py fill-observer-preflight.py external_sampler.py test_launcher.py analyze_external.py namespace_preflight.py validate_fixture.py; do
  cp "$script_dir/$file" "$RESOURCE_OUT/$file"
done
script_dir=$RESOURCE_OUT
python=$(command -v python3)
bazel=$(command -v bazel)
[[ -x $bazel ]]
startup=("--output_base=$RUNNER_TEMP/registry-bazel-output")
run_bazel() { "$bazel" "${startup[@]}" "$@"; }
export PYTHONDONTWRITEBYTECODE=1 REGISTRY_ROUTE_OUT=$RESOURCE_OUT/functional
mkdir -p "$REGISTRY_ROUTE_OUT"
printf 'phase\tclassification\texit\twitness\n' > "$REGISTRY_ROUTE_OUT/results.tsv"
: > "$REGISTRY_ROUTE_OUT/failed-groups.txt"
active= phase=setup observer_pid= failures=0
source_status() { "$python" "$script_dir/registry-evidence.py" source-status "$PWD" "$1" "${2:-}"; }
failed_group() {
  printf '%s\n' "$1" | tee -a "$REGISTRY_ROUTE_OUT/failed-groups.txt"
  failures=1
}
stop_observer() {
  [[ -n $observer_pid ]] || return 0
  local code=0
  kill -TERM "$observer_pid" 2>/dev/null || true
  for ((i=0; i<300; i++)); do
    if ! kill -0 "$observer_pid" 2>/dev/null; then break; fi
    sleep 0.1
  done
  if kill -0 "$observer_pid" 2>/dev/null; then kill -KILL "$observer_pid" 2>/dev/null || true; fi
  wait "$observer_pid" || code=$?
  observer_pid=
  printf '%s\n' "$code" > "$REGISTRY_ROUTE_OUT/fill-observation/observer.exit"
  return "$code"
}
finish() {
  local code=$? restore_code=0
  trap - EXIT INT TERM
  stop_observer || code=1
  if [[ -n $active ]]; then
    "$python" "$script_dir/registry-evidence.py" restore "$PWD" "$active" || restore_code=$?
  fi
  if [[ $restore_code != 0 || $failures != 0 ]]; then code=1; fi
  source_status final-source || code=1
  run_bazel shutdown > "$RESOURCE_OUT/shutdown.log" 2>&1 || true
  "$python" "$script_dir/registry-evidence.py" finish "$phase" "$code" "$restore_code" || code=1
  exit "$code"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
printf 'ROUTE_START utc=%s head=%s base=%s uid=%s kernel=%s\n' "$(date -u +%FT%TZ)" "$REPAIRED_HEAD" "$REGISTRY_BASE_SHA" "$(id -u)" "$(uname -r)"
run_bazel --version
ps -eo pid,ppid,etime,args > "$RESOURCE_OUT/processes-before.txt"
install_base=$(run_bazel info install_base)
[[ -x $install_base/linux-sandbox ]]
sha256sum "$script_dir"/*.py "$script_dir/registry-route.sh" "$bazel" "$install_base/linux-sandbox" > "$RESOURCE_OUT/tool-digests.txt"
printf '%s\n' 'Existing formatter launcher/sampler lifecycle qualification: run 51841271979. No historical fill peak is reused.' > "$RESOURCE_OUT/accounting-preflight-reuse.txt"
"$python" "$script_dir/namespace_preflight.py" --linux-sandbox "$install_base/linux-sandbox" 2>&1 | tee "$RESOURCE_OUT/namespace-preflight.log"
"$python" "$script_dir/fill-observer-preflight.py" --live-process > "$RESOURCE_OUT/fill-preflight.log" 2>&1
ordinary=//tools/moves/registry:registry_test
fold=//tools/moves/registry:registry_fold_test
format=//tools/moves/registry:registry_format_test
fill=//tools/moves/registry:gazelle_cache
policy=//bazel/sh:test_path_ci
export LEGION_BASE_SHA=$REGISTRY_BASE_SHA LEGION_BASE_KIND=pull-request REGISTRY_MODE=head REGISTRY_HEAD_SHA=$REPAIRED_HEAD
export REGISTRY_BASE_SHA LEGION_BASE_SNAPSHOTS
repo_env=("--repo_env=LEGION_BASE_SHA=$REGISTRY_BASE_SHA" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=REGISTRY_MODE=head "--repo_env=REGISTRY_BASE_SHA=$REGISTRY_BASE_SHA" "--repo_env=REGISTRY_HEAD_SHA=$REPAIRED_HEAD")
flags=(--config=ci --lockfile_mode=error --remote_download_minimal --skip_incompatible_explicit_targets "${repo_env[@]}" "--build_metadata=COMMIT_SHA=$REPAIRED_HEAD")
profile_flags=(--noslim_profile --experimental_profile_include_target_label --experimental_profile_include_primary_output)
test_flags=(--flaky_test_attempts=1 --runs_per_test=1 --test_size_filters=small)
gate() {
  local name=$1 control=${2:-} label
  mkdir -p "$REGISTRY_ROUTE_OUT/$name"
  for label in "$ordinary" "$fold" "$format" //bazel/tools:git "$policy"; do
    run_bazel query --lockfile_mode=error "${repo_env[@]}" --output=label "deps($label)" > "$REGISTRY_ROUTE_OUT/$name/deps-${label##*:}.txt"
  done
  source_status "$name/source-after-queries" "$control"
  "$python" "$script_dir/registry-evidence.py" gate "$name"
}
phase=initial-gate
gate initial-gate
run_bazel query --lockfile_mode=error "${repo_env[@]}" --output=label "deps($fill)" > "$REGISTRY_ROUTE_OUT/fill-deps.txt"
"$python" - "$REGISTRY_ROUTE_OUT/fill-deps.txt" <<'PY'
import sys
from pathlib import Path
labels = Path(sys.argv[1]).read_text().splitlines()
forbidden = [label for label in labels if 'pulumi' in label.lower() or '/go/gcp/compute' in label]
if not labels or forbidden:
    raise SystemExit(f'Fill dependency gate refused: {forbidden}')
PY
run_bazel query --lockfile_mode=error "${repo_env[@]}" --output=build //tools/moves/registry:all > "$REGISTRY_ROUTE_OUT/query-build.txt"
run_bazel query --lockfile_mode=error "${repo_env[@]}" --output=streamed_jsonproto //tools/moves/registry:all > "$REGISTRY_ROUTE_OUT/query.jsonl"
source_status after-structure-queries
"$python" "$script_dir/registry-evidence.py" structure
execution_root=$(run_bazel info "${flags[@]}" execution_root)
invoke() {
  local name=$1 code=0 started ended
  shift
  mkdir -p "$REGISTRY_ROUTE_OUT/$name"
  { printf '%q ' "$bazel" "${startup[@]}" test "${flags[@]}" "${test_flags[@]}" --nocache_test_results --test_output=all "$@"; printf '\n'; } > "$REGISTRY_ROUTE_OUT/$name/command.sh"
  started=$(date +%s.%N)
  run_bazel test "${flags[@]}" "${test_flags[@]}" --nocache_test_results --test_output=all "${profile_flags[@]}" \
    "--build_event_json_file=$REGISTRY_ROUTE_OUT/$name/bep.json" "--profile=$REGISTRY_ROUTE_OUT/$name/profile.json.gz" \
    "$@" > "$REGISTRY_ROUTE_OUT/$name/bazel.log" 2>&1 || code=$?
  ended=$(date +%s.%N)
  printf '%s\n' "$code" > "$REGISTRY_ROUTE_OUT/$name/exit.txt"
  source_status "$name/source-after-attempt" "$active"
  "$python" "$script_dir/registry-evidence.py" collect "$name" "$execution_root" "$started" "$ended" "$@"
}
control() {
  local name=$1 label=$ordinary case_name=TestRegistryTargetsTestEveryMap status=0
  local -a extra=()
  case $name in
    missing-tool|missing-cache|unknown-module|missing-repository) label=$format; case_name=TestDeclaredRegistryRegeneratesABazelFormatMapOnTheHeadsModuleGraph ;;
    missing-patches-base|unfiltered-comparison) case_name=TestDeclaredRegistryReadsPatchesBaseFromThePack ;;
    empty-fold-cache) label=$fold; case_name=TestDeclaredRegistryTidiesAFoldFromTheDeclaredModules ;;
    unknown-target) label=$format; case_name=TestRegistryMoves; extra+=("--run_under=//bazel/sh:test_path_ci /usr/bin/env TEST_TARGET=//tools/moves/registry:not_a_registry_target") ;;
  esac
  phase=$name
  source_status "$name/source-before-plant"
  active=$name
  "$python" "$script_dir/registry-evidence.py" plant "$PWD" "$name"
  source_status "$name/source-after-plant" "$active"
  gate "$name/gate" "$active"
  invoke "$name" "--test_arg=-test.run=^$case_name\$" "${extra[@]}" "$label"
  "$python" "$script_dir/registry-evidence.py" negative "$name" "$label" "$case_name" || status=$?
  source_status "$name/source-before-restore" "$active"
  "$python" "$script_dir/registry-evidence.py" restore "$PWD" "$active"
  active=
  source_status "$name/source-after-restore"
  if [[ $status != 0 ]]; then failed_group "$name"; fi
}
phase=build-cheap
code=0
run_bazel build "${flags[@]}" "$ordinary" "$fold" "$policy" //bazel/tools:git > "$RESOURCE_OUT/build-cheap.log" 2>&1 || code=$?
source_status after-build-cheap
if [[ $code == 0 ]]; then
  run_bazel cquery "${flags[@]}" --output=files //bazel/tools:git > "$REGISTRY_ROUTE_OUT/git-files.txt"
  source_status after-declared-git-query
  git_file=$("$python" "$script_dir/registry-evidence.py" git-path "$execution_root")
  "$git_file" --version > "$RESOURCE_OUT/declared-git-version.txt"
  [[ $(cat "$RESOURCE_OUT/declared-git-version.txt") == 'git version 2.49.1' ]]
  "$python" "$script_dir/registry-evidence.py" provenance "$REPAIRED_HEAD" "$REGISTRY_BASE_SHA" "$(git rev-parse origin/main)" "$PWD" "$git_file"
  phase=ordinary-fold
  invoke ordinary-fold "$ordinary" "$fold"
  if "$python" "$script_dir/registry-evidence.py" positive ordinary-fold "$ordinary" "$fold"; then
    for name in missing-patches-base empty-fold-cache format-to-none fold-to-ordinary rename-to-fold unfiltered-comparison; do control "$name"; done
  else
    failed_group ordinary-fold
  fi
else
  failed_group build-cheap
fi
phase=fill
mkdir -p "$REGISTRY_ROUTE_OUT/fill" "$REGISTRY_ROUTE_OUT/fill-observation"
run_bazel aquery "${flags[@]}" --output=jsonproto "mnemonic('RegistryGazelleCache', $fill)" > "$REGISTRY_ROUTE_OUT/fill/aquery.json"
source_status after-fill-aquery
"$python" "$script_dir/fill-evidence.py" spec "$PWD" "$REGISTRY_ROUTE_OUT/fill/aquery.json" "$REGISTRY_ROUTE_OUT/fill-observation/spec.json"
"$python" "$script_dir/fill-observer.py" observe "$REGISTRY_ROUTE_OUT/fill-observation/spec.json" "$REGISTRY_ROUTE_OUT/fill-observation" > "$REGISTRY_ROUTE_OUT/fill-observation/observer.log" 2>&1 &
observer_pid=$!
for ((i=0; i<300; i++)); do
  if [[ -f $REGISTRY_ROUTE_OUT/fill-observation/ready.json ]]; then break; fi
  kill -0 "$observer_pid"
  sleep 0.1
done
[[ -f $REGISTRY_ROUTE_OUT/fill-observation/ready.json ]]
"$python" - "$REGISTRY_ROUTE_OUT/fill-observation/fill-resources.raw.jsonl" <<'PY_FRESH'
import json, sys, time
from pathlib import Path
with Path(sys.argv[1]).open() as stream:
    method = json.loads(stream.readline())
ticks = method['clock_ticks_per_second']
while int(time.clock_gettime(time.CLOCK_BOOTTIME) * ticks) <= method['observer_start_boot_ticks']:
    time.sleep(1 / ticks)
PY_FRESH
started=$(date +%s.%N)
code=0
run_bazel build "${flags[@]}" "${profile_flags[@]}" --experimental_record_metrics_for_all_mnemonics \
  "--build_event_json_file=$REGISTRY_ROUTE_OUT/fill/bep.json" "--profile=$REGISTRY_ROUTE_OUT/fill/profile.json.gz" \
  "--execution_log_json_file=$REGISTRY_ROUTE_OUT/fill/exec.json" "$fill" > "$REGISTRY_ROUTE_OUT/fill/bazel.log" 2>&1 || code=$?
ended=$(date +%s.%N)
printf '%s\n' "$code" > "$REGISTRY_ROUTE_OUT/fill/exit.txt"
observer_code=0
stop_observer || observer_code=$?
source_status after-fill-build
"$python" "$script_dir/registry-evidence.py" collect fill "$execution_root" "$started" "$ended" "$fill"
if ! "$python" "$script_dir/fill-evidence.py" verify "$REGISTRY_ROUTE_OUT/fill" "$REGISTRY_ROUTE_OUT/fill-observation" "$code" "$observer_code"; then failed_group fill-observation; fi
if [[ $code != 0 ]]; then
  failed_group fill-build
else
  if ! "$python" "$script_dir/registry-evidence.py" fill "$execution_root"; then failed_group fill-inventory; fi
  phase=build-formatter
  code=0
  run_bazel build "${flags[@]}" "$format" > "$RESOURCE_OUT/build-formatter.log" 2>&1 || code=$?
  source_status after-build-formatter
  if [[ $code != 0 ]]; then
    failed_group build-formatter
  else
    bin=$(run_bazel info "${flags[@]}" bazel-bin)
    export RESOURCE_CI_RUNFILES=$bin/bazel/sh/test_path_ci.runfiles
    [[ -x $RESOURCE_CI_RUNFILES/_main/bazel/sh/test_path_refuse ]]
    export RESOURCE_CI_POLICY=$PWD/bazel/sh/test-path.sh RESOURCE_LAUNCHER=$script_dir/test_launcher.py RESOURCE_PYTHON=$python
    cat > "$RESOURCE_OUT/restore-srcdir.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
export TEST_SRCDIR=$RESOURCE_REAL_TEST_SRCDIR
unset RESOURCE_REAL_TEST_SRCDIR RESOURCE_CI_RUNFILES RESOURCE_CI_POLICY RESOURCE_LAUNCHER RESOURCE_PYTHON RESOURCE_RESTORE_SRCDIR
exec "$@"
SH
    cat > "$RESOURCE_OUT/measure-under.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
exec "$RESOURCE_PYTHON" "$RESOURCE_LAUNCHER" --socket "$RESOURCE_SUPERVISOR_SOCKET" -- \
  /bin/bash -c 'export RESOURCE_REAL_TEST_SRCDIR=$TEST_SRCDIR; export TEST_SRCDIR=$RESOURCE_CI_RUNFILES; exec /bin/bash "$RESOURCE_CI_POLICY" "$1" "${@:2}"' \
  resource-ci-policy "$RESOURCE_RESTORE_SRCDIR" "$@"
SH
    chmod 755 "$RESOURCE_OUT/restore-srcdir.sh" "$RESOURCE_OUT/measure-under.sh"
    export RESOURCE_RESTORE_SRCDIR=$RESOURCE_OUT/restore-srcdir.sh
    measure() {
      local name=$1 sampler_code=0 analysis_code=0 result_code=0 started ended
      phase=$name
      measure_status=0
      mkdir -p "$REGISTRY_ROUTE_OUT/$name"
      started=$(date +%s.%N)
      "$python" "$script_dir/external_sampler.py" --out "$RESOURCE_OUT/$name" --interval 0.25 -- \
        "$bazel" "${startup[@]}" test "${flags[@]}" "${test_flags[@]}" --nocache_test_results --test_output=all --build_tests_only \
        "--run_under=$RESOURCE_OUT/measure-under.sh" --test_env=RESOURCE_SUPERVISOR_SOCKET --test_env=RESOURCE_CI_RUNFILES \
        --test_env=RESOURCE_CI_POLICY --test_env=RESOURCE_LAUNCHER --test_env=RESOURCE_PYTHON --test_env=RESOURCE_RESTORE_SRCDIR \
        "${profile_flags[@]}" "--build_event_json_file=$REGISTRY_ROUTE_OUT/$name/bep.json" \
        "--profile=$REGISTRY_ROUTE_OUT/$name/profile.json.gz" "$format" > "$RESOURCE_OUT/$name.sampler.log" 2>&1 || sampler_code=$?
      ended=$(date +%s.%N)
      source_status "$name/source-after-attempt"
      "$python" - "$RESOURCE_OUT/$name-summary.json" "$REGISTRY_ROUTE_OUT/$name/exit.txt" <<'PY' || result_code=$?
import json, sys
from pathlib import Path
record = json.loads(Path(sys.argv[1]).read_text())
code = record['outer_exit']
if not isinstance(code, int):
    raise SystemExit('Missing outer Bazel exit; sampler exit is not its substitute')
Path(sys.argv[2]).write_text(str(code) + '\n')
PY
      "$python" "$script_dir/analyze_external.py" "$RESOURCE_OUT/$name.jsonl" --out "$RESOURCE_OUT/$name-analysis.json" --require-complete || analysis_code=$?
      "$python" "$script_dir/registry-evidence.py" collect "$name" "$execution_root" "$started" "$ended" "$format" || result_code=$?
      "$python" "$script_dir/registry-evidence.py" positive "$name" "$format" || result_code=$?
      printf 'sampler=%s\nanalysis=%s\nresult=%s\n' "$sampler_code" "$analysis_code" "$result_code" > "$REGISTRY_ROUTE_OUT/$name/stage-exits.txt"
      if [[ $sampler_code != 0 || $analysis_code != 0 || $result_code != 0 ]]; then measure_status=1; fi
    }
    measure cold
    if [[ $measure_status != 0 ]]; then failed_group cold; fi
    measure warm
    if [[ $measure_status != 0 ]]; then failed_group warm; fi
    for name in missing-tool missing-cache unknown-module missing-repository unknown-target; do control "$name"; done
  fi
fi
phase=complete
exit "$failures"
