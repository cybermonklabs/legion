#!/usr/bin/env bash
set -uo pipefail

root=${1:?usage: run.sh CHECKOUT OUTPUT_DIRECTORY}
out=${2:?usage: run.sh CHECKOUT OUTPUT_DIRECTORY}
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit $?
cd "$root" || exit $?
mkdir -p "$out" || exit $?
out=$(realpath "$out") || exit $?
[[ ! -e $out/selection-derived.json && ! -e $out/cohort380 && ! -e $out/cohort210 ]] || { printf 'Output directory already holds a cohort run\n' >&2; exit 65; }
: "${RUNNER_TEMP:?Standard hosted runner setup is required}"
: "${LEGION_TEST_DOCKER_HOST:?Start bazel/tools/test-docker.sh before running}"
: "${LEGION_TEST_NET_CGROUP:?Start bazel/tools/test-docker.sh before running}"
: "${CI:?Standard hosted CI environment is required}"
[[ $CI == true ]] || { printf 'CI must be true\n' >&2; exit 64; }
[[ -z ${TESTBRIDGE_TEST_ONLY:-}${LEGION_GO_CASE_ADAPTER:-} ]] || { printf 'Test filter or alternate adapter is forbidden\n' >&2; exit 64; }
for program in bazel bun docker python3 git sha256sum; do
  command -v "$program" >/dev/null || { printf 'Missing standard runner program: %s\n' "$program" >&2; exit 69; }
done
(cd "$packet" && sha256sum --check SHA256SUMS) || exit $?
python3 "$packet/collect.py" verify-source "$packet" after || exit $?
DOCKER_HOST=$LEGION_TEST_DOCKER_HOST docker version > "$out/docker-version.txt" 2>&1 || exit $?
[[ -w /sys/fs/cgroup$LEGION_TEST_NET_CGROUP/cgroup.procs ]] || { printf 'Isolated test cgroup is not writable\n' >&2; exit 69; }
git diff --binary > "$out/tracked-diff.patch" || exit $?
sha256sum "$packet/repair.patch" "$packet/diagnostics.patch" "$out/tracked-diff.patch" > "$out/input-sha256.txt" || exit $?
cp "$packet/source-manifest.json" "$packet/selection-static.json" "$packet/cohort-input.json" "$packet/schedule-declared-tests.txt" "$packet/cohort380.txt" "$packet/cohort210.txt" "$packet/SHA256SUMS" "$out/" || exit $?
python3 "$packet/collect.py" selection "$packet" "$out/selection-derived.json" || exit $?
python3 "$packet/collect.py" envelope "$out/envelope.json" || exit $?

mapfile -t cohort380 < "$packet/cohort380.txt"
mapfile -t cohort210 < "$packet/cohort210.txt"
targets=("${cohort380[@]}" "${cohort210[@]}")
common=(--config=ci --remote_download_minimal --jobs=64 --keep_going
  "--sandbox_writable_path=/sys/fs/cgroup$LEGION_TEST_NET_CGROUP"
  "--build_metadata=COMMIT_SHA=d5e2aad52dc8512a3ed07f41996f1c7ded3a969f"
  --nobuild_event_json_file_path_conversion)
test_selection=(--test_tag_filters=-manual --build_tests_only "--test_timeout=60,300,900,4200")
startup=(--host_jvm_args=-Xmx1536m)
status=0
mkdir -p "$out/queries" || exit $?
for label in "${targets[@]}"; do
  name=${label##*:}
  bazel "${startup[@]}" query --output=build "$label" > "$out/queries/$name.query.txt" || exit $?
done
build_command=(bazel "${startup[@]}" build "${common[@]}" "${test_selection[@]}" "${targets[@]}" "--build_event_json_file=$out/build-bep.json")
printf '%q ' "${build_command[@]}" > "$out/build-command.txt"
printf '\n' >> "$out/build-command.txt"
"${build_command[@]}" > "$out/build.log" 2>&1 || exit $?
DOCKER_HOST=$LEGION_TEST_DOCKER_HOST bazel "${startup[@]}" run "${common[@]}" //bazel/images:ci_nats_2_15_4_alpine > "$out/preload-image.log" 2>&1 || exit $?
bazel "${startup[@]}" info --config=ci bazel-testlogs > "$out/testlogs-path.txt" || exit $?
for cohort in cohort380 cohort210; do
  arm="$out/$cohort"
  mkdir "$arm" || exit $?
  mapfile -t selected < "$packet/$cohort.txt"
  python3 "$packet/collect.py" verify-source "$packet" after || exit $?
  python3 "$packet/collect.py" envelope "$arm/before.json" || exit $?
  command=(bazel "${startup[@]}" test "${common[@]}" "${test_selection[@]}"
    --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1
    --test_output=all --nozip_undeclared_test_outputs
    "--build_event_json_file=$arm/bep.json" "${selected[@]}")
  printf '%q ' "${command[@]}" > "$arm/command.txt"
  printf '\n' >> "$arm/command.txt"
  sha256sum "$arm/command.txt" "$packet/$cohort.txt" > "$arm/command-sha256.txt" || exit $?
  "${command[@]}" > "$arm/bazel.log" 2>&1
  rc=$?
  printf '%s\n' "$rc" > "$arm/bazel-exit.txt"
  [[ $rc == 0 || $status != 0 ]] || status=$rc
  python3 "$packet/collect.py" envelope "$arm/after.json" || { [[ $status != 0 ]] || status=70; }
  python3 "$packet/collect.py" collect "$out/testlogs-path.txt" "$arm" "$packet" "$cohort"
  rc=$?
  printf '%s\n' "$rc" > "$arm/collector-exit.txt"
  [[ $rc == 0 || $status != 0 ]] || status=$rc
done
python3 "$packet/collect.py" compare "$out" "$packet"
rc=$?
[[ $rc == 0 || $status != 0 ]] || status=$rc
printf '%s\n' "$status" > "$out/runner-exit.txt"
exit "$status"
