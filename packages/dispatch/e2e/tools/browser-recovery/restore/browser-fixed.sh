#!/usr/bin/env bash
set -euo pipefail
inputs=$1
mode=$2
out=/work/mainwatch
mkdir -p "$out"
exec > >(tee "$out/summary.log") 2>&1
base=6aad29e32c440c9bcfb50eaf155a82f9d375d913
expected=e242c2bee817c19d2a78add409a997916e222a01
scratch=$(mktemp -d "$RUNNER_TEMP/browser-B0.XXXXXXXX")
mkdir -p "$scratch/bin" "$scratch/conf"
source .github/scripts/ci-tools.sh
source bazel/full-suite.sh
ci_tools_fetch bazel "$scratch/bin/bazel"
ci_tools_fetch bazel-diff "$scratch/bin/bazel-diff"
chmod 755 "$scratch/bin/bazel" "$scratch/bin/bazel-diff"
export PATH="$scratch/bin:$PATH"
test "$(git rev-parse HEAD)" = "$base"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$scratch/snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
test "${#resource_args[@]}" -gt 0
repo=(--repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=LEGION_BASE_SNAPSHOTS="$scratch/snapshots")
flags=(--config=ci --keep_going "${resource_args[@]}" "${repo[@]}" --test_tag_filters=-manual --test_timeout=60,300,900,4200 --nocache_test_results --nozip_undeclared_test_outputs --build_metadata=COMMIT_SHA="$base")
printf 'settings %s\n' "${flags[*]}"
bz() { bazel --host_jvm_args=-Xmx16g "$@"; }
compose() {
 git apply "$inputs/b0-fixed.patch"
 git add --pathspec-from-file="$inputs/paths"
 test "$(git write-tree)" = "$expected"
 echo "integrated tree $(git write-tree)"
}
run() {
 local arm=$1 start=$SECONDS code=0
 shift
 mkdir -p "$out/$arm"
 echo "ARM $arm $*"
 bz test "${flags[@]}" --build_event_json_file="$out/$arm/bep.json" "$@" >"$out/$arm/bazel.log" 2>&1 || code=$?
 echo "$arm exit=$code elapsed=$((SECONDS-start))"
 grep -E '^(ERROR: |//packages/|Executed )' "$out/$arm/bazel.log" || true
 "$RT_STORE" put "$out/$arm/bazel.log" "$arm.log"
 "$RT_STORE" put "$out/$arm/bep.json" "$arm.bep"
 local logs
 logs=$(bz info --config=ci bazel-testlogs)
 mkdir -p "$out/$arm/testlogs/packages/dispatch"
 for target in "$@"; do
   name=${target##*:}
   if [[ -d $logs/packages/dispatch/$name ]]; then cp -RL "$logs/packages/dispatch/$name" "$out/$arm/testlogs/packages/dispatch/"; fi
 done
 echo "$code" >"$out/$arm/exit"
}
measure() {
 local arm=$1 code=0
 (cd packages/dispatch && bun e2e/tools/lane-cost.ts --records "$out/$arm" --requests "$out/$arm" --seed-share 0.05 --seed-requests 2 --no-duplicate-seeds --json) >"$out/$arm-cost.json" 2>"$out/$arm-cost.err" || code=$?
 echo "lane cost $arm exit=$code"
 cat "$out/$arm-cost.err"
 if [[ -s $out/$arm-cost.json ]]; then "$RT_STORE" put "$out/$arm-cost.json" "$arm-cost.json"; fi
 echo "$code" >"$out/$arm/cost-exit"
}
if [[ $mode == foot ]]; then
 labels=(//packages/dispatch:e2e_full_shard_{2047..2052})
 echo "base tree $(git write-tree)"
 git worktree add --quiet --detach "$scratch/base" "$base"
 compose
 status=0
 for i in 1 2 3 4 5; do
   arms=(base head)
   if ((i % 2 == 0)); then arms=(head base); fi
   for side in "${arms[@]}"; do
     arm="$side-$i"
     if [[ $side == base ]]; then
       (cd "$scratch/base" && run "$arm" "${labels[@]}")
     else
       run "$arm" "${labels[@]}"
     fi
     measure "$arm"
     if [[ $(cat "$out/$arm/exit") != 0 ]];then status=1;fi
     expected_cost=0
     if [[ $side == base ]];then expected_cost=1;fi
     if [[ $(cat "$out/$arm/cost-exit") != "$expected_cost" ]]; then status=1;fi
   done
 done
 exit "$status"
fi
compose
targets=(//packages/dispatch:e2e_full_shard_1084 //packages/dispatch:browser_cost_tools_test //packages/dispatch:cross_build_driver_test //packages/dispatch:typecheck_e2e //packages/dispatch:e2e_multiprocess_sign_in //packages/dispatch:e2e_cross_build_previous_transport)
build=0
bz build --config=ci --keep_going "${resource_args[@]}" "${repo[@]}" --build_tag_filters=-manual --build_metadata=COMMIT_SHA="$base" --build_event_json_file="$out/build.bep" "${targets[@]}" //packages/envoy/internal/dispatch/delivery:delivery >"$out/build.log" 2>&1 || build=$?
echo "targeted compile exit=$build"
"$RT_STORE" put "$out/build.log" build.log
test "$build" = 0
pg=packages/dispatch/e2e/harness-postgres.ts
cp "$pg" "$scratch/original.ts"
python3 - "$pg" <<'PY'
import pathlib,sys
p=pathlib.Path(sys.argv[1]);s=p.read_text();line='  search_builtin_ranking: "server",\n';assert s.count(line)==1;p.write_text(s.replace(line,''))
PY
run no-class //packages/dispatch:e2e_full_shard_1084
cp "$scratch/original.ts" "$pg"
git diff --exit-code -- packages/dispatch
test "$(git write-tree)" = "$expected"
negative=1
if [[ $(cat "$out/no-class/exit") = 3 ]] && grep -F 'search_builtin_ranking has no class (catalog: server)' "$out/no-class/bazel.log"; then negative=0; fi
echo "negative control status=$negative"
run lifecycle //packages/dispatch:e2e_full_shard_1084 //packages/dispatch:browser_cost_tools_test //packages/dispatch:cross_build_driver_test //packages/dispatch:typecheck_e2e //packages/dispatch:e2e_multiprocess_sign_in //packages/dispatch:e2e_cross_build_previous_transport
inventory=0
LEGION_BASE_SHA=$base LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS=$scratch/snapshots bash bazel/check-inventory.sh >"$out/inventory.log" 2>&1 || inventory=$?
echo "inventory exit=$inventory"
cat "$out/inventory.log"
test "$inventory" = 0
test "$negative" = 0
test "$(cat "$out/lifecycle/exit")" = 0
