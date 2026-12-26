#!/usr/bin/env bash
set -uo pipefail
root=${1:?usage: run.sh CHECKOUT OUTPUT_DIRECTORY}
out=${2:?usage: run.sh CHECKOUT OUTPUT_DIRECTORY}
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit $?
cd "$root" || exit $?
mkdir -p "$out" || exit $?
out=$(realpath "$out") || exit $?
: "${RUNNER_TEMP:?Standard hosted runner setup is required}"
: "${LEGION_TEST_DOCKER_HOST:?Start the repository test Docker}"
: "${LEGION_TEST_NET_CGROUP:?Start the repository test Docker}"
[[ ${CI:-} == true ]] || exit 64
[[ -z ${TESTBRIDGE_TEST_ONLY:-}${LEGION_GO_CASE_ADAPTER:-} ]] || exit 64
(cd "$packet" && sha256sum --check SHA256SUMS) || exit $?
[[ $(git rev-parse HEAD) == "$(cat "$packet/head")" ]] || exit 65
mapfile -t confirmation < "$packet/confirmation-labels.txt"
mapfile -t workload < "$packet/cost-labels.txt"
startup=(--host_jvm_args=-Xmx1536m)
common=(--config=ci --remote_download_minimal --jobs=64 --keep_going
  "--sandbox_writable_path=/sys/fs/cgroup$LEGION_TEST_NET_CGROUP"
  "--build_metadata=COMMIT_SHA=$(cat "$packet/head")"
  --nobuild_event_json_file_path_conversion)
selection=(--test_tag_filters=-manual --build_tests_only "--test_timeout=60,300,900,4200")
status=0
run_group() {
  local group=$1 rc
  shift
  local arm="$out/$group"
  mkdir "$arm" || return $?
  local -a labels=("$@")
  printf '%s\n' "${labels[@]}" > "$arm/labels.txt"
  git diff --binary > "$arm/source.patch" || return $?
  local -a build=(bazel "${startup[@]}" build "${common[@]}" "${labels[@]}" "--build_event_json_file=$arm/build-bep.json")
  printf '%q ' "${build[@]}" > "$arm/build-command.txt"
  printf '\n' >> "$arm/build-command.txt"
  "${build[@]}" > "$arm/build.log" 2>&1 || return $?
  bazel "${startup[@]}" info --config=ci bazel-testlogs > "$arm/testlogs-path.txt" || return $?
  local -a command=(bazel "${startup[@]}" test "${common[@]}" "${selection[@]}"
    --local_test_jobs=1 --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1
    --test_output=all --nozip_undeclared_test_outputs
    "--build_event_json_file=$arm/bep.json" "${labels[@]}")
  printf '%q ' "${command[@]}" > "$arm/command.txt"
  printf '\n' >> "$arm/command.txt"
  "${command[@]}" > "$arm/bazel.log" 2>&1
  rc=$?
  printf '%s\n' "$rc" > "$arm/bazel-exit.txt"
  [[ $rc == 0 || $status != 0 ]] || status=$rc
  python3 "$packet/collect.py" "$(cat "$arm/testlogs-path.txt")" "$arm" "$packet"
  rc=$?
  printf '%s\n' "$rc" > "$arm/collector-exit.txt"
  [[ $rc == 0 || $status != 0 ]] || status=$rc
}
DOCKER_HOST=$LEGION_TEST_DOCKER_HOST bazel "${startup[@]}" run "${common[@]}" //bazel/images:ci_nats_2_15_4_alpine > "$out/preload-image.log" 2>&1 || exit $?
run_group confirmation "${confirmation[@]}" || exit $?
git apply --check "$packet/diagnostics.patch" && git apply "$packet/diagnostics.patch" || exit $?
run_group workload "${workload[@]}" || exit $?
printf '%s\n' "$status" > "$out/runner-exit.txt"
exit "$status"
