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
lscpu > "$out/lscpu.txt"
mapfile -t labels < "$packet/split-labels.txt"
startup=(--host_jvm_args=-Xmx1536m)
common=(--config=ci --remote_download_minimal --jobs=64 --keep_going
  "--sandbox_writable_path=/sys/fs/cgroup$LEGION_TEST_NET_CGROUP"
  "--build_metadata=COMMIT_SHA=$(cat "$packet/head")"
  --nobuild_event_json_file_path_conversion)
selection=(--test_tag_filters=-manual --build_tests_only "--test_timeout=60,300,900,4200")
arm="$out/split-cohort"
mkdir "$arm" || exit $?
printf '%s\n' "${labels[@]}" > "$arm/labels.txt"
git diff --binary > "$arm/source.patch" || exit $?
DOCKER_HOST=$LEGION_TEST_DOCKER_HOST bazel "${startup[@]}" run "${common[@]}" //bazel/images:ci_nats_2_15_4_alpine > "$out/preload-image.log" 2>&1 || exit $?
build=(bazel "${startup[@]}" build "${common[@]}" "${labels[@]}" "--build_event_json_file=$arm/build-bep.json")
printf '%q ' "${build[@]}" > "$arm/build-command.txt"
printf '\n' >> "$arm/build-command.txt"
"${build[@]}" > "$arm/build.log" 2>&1 || exit $?
bazel "${startup[@]}" info --config=ci bazel-testlogs > "$arm/testlogs-path.txt" || exit $?
command=(bazel "${startup[@]}" test "${common[@]}" "${selection[@]}"
  --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1
  --test_output=all --nozip_undeclared_test_outputs
  "--build_event_json_file=$arm/bep.json" "${labels[@]}")
printf '%q ' "${command[@]}" > "$arm/command.txt"
printf '\n' >> "$arm/command.txt"
"${command[@]}" > "$arm/bazel.log" 2>&1
rc=$?
printf '%s\n' "$rc" > "$arm/bazel-exit.txt"
status=$rc
python3 "$packet/collect.py" "$(cat "$arm/testlogs-path.txt")" "$arm" "$packet"
crc=$?
printf '%s\n' "$crc" > "$arm/collector-exit.txt"
[[ $crc == 0 || $status != 0 ]] || status=$crc
printf '%s\n' "$status" > "$out/runner-exit.txt"
exit "$status"
