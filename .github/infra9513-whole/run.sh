#!/usr/bin/env bash
set -uo pipefail
usage='usage: run.sh suite|others|controls CHECKOUT OUTPUT_DIRECTORY'
part=${1:?$usage}
root=${2:?$usage}
out=${3:?$usage}
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit $?
cd "$root" || exit $?
mkdir -p "$out" || exit $?
out=$(realpath "$out") || exit $?
: "${LEGION_TEST_DOCKER_HOST:?Start the repository test Docker}"
: "${LEGION_TEST_NET_CGROUP:?Start the repository test Docker}"
(cd "$packet" && sha256sum --check SHA256SUMS) || exit $?
[[ $(git rev-parse HEAD) == "$(cat "$packet/head")" ]] || exit 65
lscpu > "$out/lscpu.txt"
grep -hE 'nats-io/nats-server|^replace .*nats' packages/envoy/go.mod packages/envoy/infra/go.mod packages/daemon/go.mod > "$out/server-pins.txt"
package=//packages/envoy/internal/catchup
base=$(cat "$packet/base")
snapshots=$(mktemp -d "${RUNNER_TEMP:?}/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots" > "$out/stage-base.log" 2>&1 || exit $?
crowd=()
case ${CROWD:?crowded or four} in
  crowded) ;;
  four) crowd=(--local_test_jobs=4) ;;
  *) exit 64 ;;
esac
common=(--config=ci --jobs=64 --keep_going "--sandbox_writable_path=/sys/fs/cgroup$LEGION_TEST_NET_CGROUP" --nobuild_event_json_file_path_conversion
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")
proof=(--remote_download_minimal "--test_timeout=60,300,900,4200" --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1 --nozip_undeclared_test_outputs)
status=0
note() { printf '%s=%s\n' "$1" "$2" | tee -a "$out/steps.txt"; [[ $2 == 0 ]] || status=1; }
selected=0
for module in packages/envoy packages/daemon packages/envoy/infra; do
  go -C "$module" list -m github.com/nats-io/nats-server/v2 || selected=1
done > "$out/server-selected.txt" 2>&1
note server_selected "$selected"
images() {
  local image
  for image in "$@"; do
    DOCKER_HOST=$LEGION_TEST_DOCKER_HOST bazel run "${common[@]}" --remote_download_minimal "$image" >> "$out/preload-image.log" 2>&1
    note "image_${image##*:}" $?
  done
}
arm=$out/$part
mkdir -p "$arm"
bazel info --config=ci bazel-testlogs > "$arm/testlogs-path.txt" 2> /dev/null
if [[ $part == controls ]]; then
  PROOF_OUT=$arm python3 "$packet/controls.py" > "$arm/controls.log" 2>&1
  note controls $?
  git diff --exit-code > "$arm/left-over.diff"
  note source_restored $?
elif [[ $part == suite ]]; then
  bazel query "tests($package:catchup_natslive_test)" 2> "$out/query.log" | sort -u > "$out/suite.txt"
  note suite_query "${PIPESTATUS[0]}"
  LC_ALL=C sort "$packet/labels.txt" | cmp - <(LC_ALL=C sort "$out/suite.txt") > "$out/suite-diff.txt" 2>&1
  note suite_as_expected $?
  inner=$package:catchup_natslive_sharded_test_inner
  bazel build "${common[@]}" --remote_download_outputs=toplevel "$inner" > "$out/inner.log" 2>&1
  note inner_build $?
  binary=$(bazel info execution_root 2> /dev/null)/$(bazel cquery "${common[@]}" --output=files "$inner" 2> /dev/null | tail -1)
  (cd packages/envoy/internal/catchup && GO_TEST_WRAP=0 "$binary" -test.list '^(Test|Fuzz|Example)') > "$out/compiled-declared.txt" 2> "$out/list.err"
  note compiled_list $?
  cmp "$out/compiled-declared.txt" "$packet/source-declared.txt" > "$out/order.txt" 2>&1
  note order_as_derived $?
  go run ./tools/tagged-tests --tag natslive packages/envoy/internal/catchup > "$out/selector.txt" 2> "$out/selector.err"
  note selector $?
  images //bazel/images:ci_nats_2_15_4_alpine
  cp "$packet/labels.txt" "$arm/labels.txt"
  printf 'set=%s flags=%s\n' "$CROWD" "${crowd[*]:-none}" > "$out/crowd.txt"
  bazel test "${common[@]}" "${proof[@]}" ${crowd[@]+"${crowd[@]}"} --test_output=all "--build_event_json_file=$arm/bep.json" "$package:catchup_natslive_test" > "$arm/bazel.log" 2>&1
  note whole_suite $?
else
  LEGION_BASE_SHA=$base bash bazel/check-inventory.sh > "$out/inventory.log" 2>&1
  note inventory $?
  images //bazel/images:ci_nats_2_15_4_alpine
  cp "$packet/source-labels.txt" "$arm/labels.txt"
  mapfile -t labels < "$packet/source-labels.txt"
  bazel test "${common[@]}" "${proof[@]}" --test_output=errors "--build_event_json_file=$arm/bep.json" "${labels[@]}" > "$arm/bazel.log" 2>&1
  note other_targets $?
fi
exit "$status"
