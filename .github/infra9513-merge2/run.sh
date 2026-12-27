#!/usr/bin/env bash
set -uo pipefail
root=${1:?usage: run.sh CHECKOUT OUTPUT_DIRECTORY}
out=${2:?usage: run.sh CHECKOUT OUTPUT_DIRECTORY}
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit $?
cd "$root" || exit $?
mkdir -p "$out" || exit $?
out=$(realpath "$out") || exit $?
: "${LEGION_TEST_DOCKER_HOST:?Start the repository test Docker}"
: "${LEGION_TEST_NET_CGROUP:?Start the repository test Docker}"
(cd "$packet" && sha256sum --check SHA256SUMS) || exit $?
[[ $(git rev-parse HEAD) == "$(cat "$packet/head")" ]] || exit 65
lscpu > "$out/lscpu.txt"
package=//packages/envoy/internal/catchup
common=(--config=ci --jobs=64 --keep_going "--sandbox_writable_path=/sys/fs/cgroup$LEGION_TEST_NET_CGROUP" --nobuild_event_json_file_path_conversion)
status=0
note() { printf '%s=%s\n' "$1" "$2" | tee -a "$out/steps.txt"; [[ $2 == 0 ]] || status=1; }
LEGION_BASE_SHA=$(cat "$packet/base") bash bazel/check-inventory.sh > "$out/inventory.log" 2>&1
note inventory $?
bazel test "${common[@]}" --remote_download_minimal --nocache_test_results --test_output=all "--build_event_json_file=$out/checks-bep.json" //:gazelle_test "$package:catchup_natslive_sharded_test_shards_test" > "$out/checks.log" 2>&1
note gazelle_and_shard_checker $?
bazel query "tests($package:catchup_natslive_test)" 2> "$out/query.log" | sort -u > "$out/suite.txt"
note suite_query "${PIPESTATUS[0]}"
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
mkdir -p "$out/source"
cp "$packet/source-labels.txt" "$out/source/labels.txt"
mapfile -t source_labels < "$packet/source-labels.txt"
bazel test "${common[@]}" --remote_download_minimal "--test_timeout=60,300,900,4200" --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1 --test_output=errors \
  "--build_event_json_file=$out/source/bep.json" "${source_labels[@]}" > "$out/source/bazel.log" 2>&1
note source_and_codecs $?
DOCKER_HOST=$LEGION_TEST_DOCKER_HOST bazel run "${common[@]}" --remote_download_minimal //bazel/images:ci_nats_2_15_4_alpine > "$out/preload-image.log" 2>&1
note image $?
arm=$out/long
mkdir -p "$arm"
cp "$packet/labels.txt" "$arm/labels.txt"
mapfile -t labels < "$packet/labels.txt"
bazel info --config=ci bazel-testlogs > "$arm/testlogs-path.txt" 2> /dev/null
bazel test "${common[@]}" --remote_download_minimal --test_tag_filters=-manual --build_tests_only "--test_timeout=60,300,900,4200" \
  --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1 --test_output=all --nozip_undeclared_test_outputs \
  "--build_event_json_file=$arm/bep.json" "${labels[@]}" > "$arm/bazel.log" 2>&1
note long_targets $?
python3 "$packet/collect.py" "$(cat "$arm/testlogs-path.txt")" "$arm" "$packet"
note collector $?
exit "$status"
