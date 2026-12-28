#!/usr/bin/env bash
set -euo pipefail
inputs=$1
mode=${2:-observe}
out=/work/mainwatch
mkdir -p "$out"
exec > >(tee "$out/summary.log") 2>&1
base=6aad29e32c440c9bcfb50eaf155a82f9d375d913
expected=dba8a65dc0499bd45548205c96fc375481b61071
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
 git apply "$inputs/b0-final.patch"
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
prepare() {
 local arm=$1 rc=0
 shift
 bz build --config=ci --keep_going "${resource_args[@]}" "${repo[@]}" --build_tag_filters=-manual --build_metadata=COMMIT_SHA="$base" "$@" >"$out/$arm.compile.log" 2>&1 || rc=$?
 echo "compile $arm exit=$rc"; "$RT_STORE" put "$out/$arm.compile.log" "$arm.compile.log"
 if ((rc));then grep -E '(ERROR|error |failed)' "$out/$arm.compile.log" || true;exit 1;fi
}
measure() {
 local arm=$1 code=0
 (cd packages/dispatch && bun e2e/tools/lane-cost.ts --records "$out/$arm" --requests "$out/$arm" --seed-share 0.05 --seed-requests 2 --no-duplicate-seeds --json) >"$out/$arm-cost.json" 2>"$out/$arm-cost.err" || code=$?
 echo "lane cost $arm exit=$code"
 cat "$out/$arm-cost.err"
 if [[ -s $out/$arm-cost.json ]]; then "$RT_STORE" put "$out/$arm-cost.json" "$arm-cost.json"; fi
 echo "$code" >"$out/$arm/cost-exit"
}

labels=(//packages/dispatch:e2e_full_shard_2047 //packages/dispatch:e2e_full_shard_2051)
check() {
 local arm=$1
 run "$arm" "${labels[@]}"
 test "$(cat "$out/$arm/exit")" = 0
 if ! python3 "$inputs/report.py" "$out/$arm"; then
   echo "UNKNOWN $arm reader failed" | tee "$out/$arm/reader-failure"
   measure "$arm"
   return
 fi
 "$RT_STORE" put "$out/$arm/measurements.tsv" "$arm-measurements.tsv"
 "$RT_STORE" put "$out/$arm/targets.tsv" "$arm-targets.tsv"
 measure "$arm"
}
install_probe() {
 local e=packages/dispatch/e2e
 cp "$inputs/first-page-evidence.ts" "$e/"
 sha256sum "$e/first-page-evidence.ts" "$inputs/observe.py" "$inputs/report.py"
 git apply "$inputs/instrument-$1.patch"
}
git worktree add --quiet --detach "$scratch/base" "$base"
compose
install_probe head
echo "60809bdd9fcd578f15a61af654966ea9eed4bb03487a639b90055e0d5f250a20  $inputs/pilot-1-out.tar.gz" | sha256sum -c -
tar -xzf "$inputs/pilot-1-out.tar.gz" -C "$scratch" mainwatch/witness
saved=$scratch/mainwatch/witness
test "$(cat "$saved/exit")" = 0
folder=$out/witness
mkdir -p "$folder/blob-report"
cp "$saved/testlogs/packages/dispatch/pilot_load_witness/test.outputs/blob-report/"*.zip "$folder/blob-report/"
cp "$saved/testlogs/packages/dispatch/pilot_load_witness/test.outputs/playwright-report.json" "$folder/"
python3 "$inputs/check-witness.py" "$folder"
python3 "$inputs/controls.py" "$folder" | tee "$out/boundaries.log"
"$RT_STORE" put "$out/boundaries.log" boundaries.log
prepare reference "${labels[@]}"
check reference
git apply "$inputs/prepared.patch"
check full1
git apply "$inputs/filter.patch"
check selected1
check selected2
git apply --reverse "$inputs/filter.patch"
check full2
(
 cd "$scratch/base"
 install_probe base
 prepare base "${labels[@]}"
 check base
)
python3 - "$out" <<'PY'
import csv,sys,pathlib,json
root=pathlib.Path(sys.argv[1]); rows=[]
for arm in ['reference','full1','selected1','selected2','full2','base']:
    assert not (root/arm/'reader-failure').exists(),('UNKNOWN reader',arm)
    g=json.loads((root/arm/'gates.json').read_text())
    if arm.startswith('selected'): assert g['maxRequests']<=2 and g['duplicateRows']==0,g
    with (root/arm/'measurements.tsv').open()as f: group=list(csv.DictReader(f,delimiter='\t'))
    assert len(group)==9;rows.append((arm,sum(int(r['setup'])for r in group)/sum(int(r['duration'])for r in group)))
print('ACTUAL SETUP/LIVE LOAD',rows)
if any(value>0.05 or (root/arm/'cost-exit').read_text().strip()!='0' for arm,value in rows if arm.startswith('selected')):sys.exit(1)
PY
