#!/usr/bin/env bash
set -uo pipefail

root=${1:?usage: run.sh CHECKOUT OUTPUT_DIRECTORY}
out=${2:?usage: run.sh CHECKOUT OUTPUT_DIRECTORY}
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit $?
cd "$root" || exit $?
mkdir -p "$out" || exit $?
out=$(realpath "$out") || exit $?
: "${RUNNER_TEMP:?standard hosted runner setup is required}"
: "${LEGION_TEST_DOCKER_HOST:?start bazel/tools/test-docker.sh before running}"
: "${LEGION_TEST_NET_CGROUP:?start bazel/tools/test-docker.sh before running}"
: "${CI:?standard hosted CI environment is required}"
[[ $CI == true ]] || { printf 'CI must be true\n' >&2; exit 64; }
[[ -z ${TESTBRIDGE_TEST_ONLY:-}${LEGION_GO_CASE_ADAPTER:-} ]] || { printf 'test filter or alternate adapter is forbidden\n' >&2; exit 64; }
for program in bazel bun docker python3 git sha256sum; do
  command -v "$program" >/dev/null || { printf 'missing standard runner program: %s\n' "$program" >&2; exit 69; }
done
[[ $(git rev-parse HEAD) == d5e2aad52dc8512a3ed07f41996f1c7ded3a969f ]] || { printf 'checkout is not the frozen base\n' >&2; exit 65; }
(cd "$packet" && sha256sum --check SHA256SUMS) || exit $?
DOCKER_HOST=$LEGION_TEST_DOCKER_HOST docker version > "$out/docker-version.txt" 2>&1 || exit $?
[[ -w /sys/fs/cgroup$LEGION_TEST_NET_CGROUP/cgroup.procs ]] || { printf 'isolated test cgroup is not writable\n' >&2; exit 69; }
python3 "$packet/collect.py" verify-source "$packet/source-manifest.json" after || exit $?
git diff --binary > "$out/tracked-diff.patch" || exit $?
sha256sum "$packet/repair.patch" "$packet/diagnostics.patch" "$out/tracked-diff.patch" > "$out/input-sha256.txt" || exit $?
cp "$packet/source-manifest.json" "$packet/selection-static.json" "$packet/SHA256SUMS" "$out/" || exit $?
python3 "$packet/collect.py" envelope "$out/envelope.json" || exit $?

targets=(
  //packages/envoy/internal/catchup:catchup_natslive_sharded_test_shard_210
  //packages/envoy/internal/catchup:catchup_natslive_sharded_test_shard_380
)
resources=(--local_resources=cpu=4 --local_resources=memory=6000)
common=(--config=ci --keep_going --jobs=1 "${resources[@]}"
  "--sandbox_writable_path=/sys/fs/cgroup$LEGION_TEST_NET_CGROUP"
  "--build_metadata=COMMIT_SHA=d5e2aad52dc8512a3ed07f41996f1c7ded3a969f"
  --nobuild_event_json_file_path_conversion)
startup=(--host_jvm_args=-Xmx1536m)
status=0
for label in "${targets[@]}"; do
  name=${label##*:}
  bazel "${startup[@]}" query --output=build "$label" > "$out/$name.query.txt" || exit $?
done
bazel "${startup[@]}" build "${common[@]}" "${targets[@]}" --build_event_json_file="$out/build-bep.json" > "$out/build.log" 2>&1 || exit $?
DOCKER_HOST=$LEGION_TEST_DOCKER_HOST bazel "${startup[@]}" run "${common[@]}" //bazel/images:ci_nats_2_15_4_alpine > "$out/preload-image.log" 2>&1 || exit $?
bazel "${startup[@]}" info --config=ci bazel-testlogs > "$out/testlogs-path.txt" || exit $?
for admission in 1 2; do
  arm="$out/jobs-$admission"
  mkdir -p "$arm" || exit $?
  python3 "$packet/collect.py" verify-source "$packet/source-manifest.json" after || exit $?
  python3 "$packet/collect.py" envelope "$arm/before.json" || exit $?
  command=(bazel "${startup[@]}" test "${common[@]}" --jobs=2
    "--local_test_jobs=$admission" --nocache_test_results --runs_per_test=1
    --flaky_test_attempts=1 --test_timeout=60,300,900,4200
    --test_output=all --build_tests_only --nozip_undeclared_test_outputs
    "--build_event_json_file=$arm/bep.json" "${targets[@]}")
  printf '%q ' "${command[@]}" > "$arm/command.txt"
  printf '\n' >> "$arm/command.txt"
  "${command[@]}" > "$arm/bazel.log" 2>&1
  rc=$?
  printf '%s\n' "$rc" > "$arm/bazel-exit.txt"
  [[ $rc == 0 || $status != 0 ]] || status=$rc
  python3 "$packet/collect.py" envelope "$arm/after.json" || { [[ $status != 0 ]] || status=70; }
  python3 "$packet/collect.py" collect "$out/testlogs-path.txt" "$arm" "$packet/selection-static.json"
  rc=$?
  [[ $rc == 0 || $status != 0 ]] || status=$rc
done
python3 "$packet/collect.py" compare "$out"
rc=$?
[[ $rc == 0 || $status != 0 ]] || status=$rc
printf '%s\n' "$status" > "$out/runner-exit.txt"
exit "$status"
