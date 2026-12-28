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
measure() {
 local arm=$1 code=0
 (cd packages/dispatch && bun e2e/tools/lane-cost.ts --records "$out/$arm" --requests "$out/$arm" --seed-share 0.05 --seed-requests 2 --no-duplicate-seeds --json) >"$out/$arm-cost.json" 2>"$out/$arm-cost.err" || code=$?
 echo "lane cost $arm exit=$code"
 cat "$out/$arm-cost.err"
 if [[ -s $out/$arm-cost.json ]]; then "$RT_STORE" put "$out/$arm-cost.json" "$arm-cost.json"; fi
 echo "$code" >"$out/$arm/cost-exit"
}
labels=(//packages/dispatch:e2e_full_shard_{2047..2052})
prepare() {
 local arm=$1 rc=0
 shift
 bz build --config=ci --keep_going "${resource_args[@]}" "${repo[@]}" --build_tag_filters=-manual --build_metadata=COMMIT_SHA="$base" "$@" >"$out/$arm.compile.log" 2>&1 || rc=$?
 echo "compile $arm exit=$rc"; "$RT_STORE" put "$out/$arm.compile.log" "$arm.compile.log"
 if ((rc));then grep -E '(ERROR|error |failed)' "$out/$arm.compile.log" || true;exit 1;fi
}
trace() {
 local arm=$1
 python3 - "$out/$arm" <<'PY'
import sys,pathlib,re
from collections import Counter
p=pathlib.Path(sys.argv[1]); lines=[]
for f in p.rglob('*.log'):
 if f.name=='bazel.log':continue
 if 'postgres.log' in f.name or 'dispatch' in f.name or f.name=='test.log':
  txt=f.read_text(errors='replace').splitlines(); markers=[l for l in txt if re.search('connection authorized|B0_write|B0_acquire|B0_replace|B0_commit_seen',l)];
  if markers:lines.append([str(f.relative_to(p)),len(markers),sum('connection authorized' in l for l in markers),sum('B0_acquire' in l for l in markers),sum('B0_replace' in l for l in markers),sum('B0_write' in l for l in markers),sum('B0_commit_seen' in l for l in markers)])
(p/'observations.tsv').write_text('\n'.join('\t'.join(map(str,x)) for x in lines)+'\n');print(p.name,'files with markers',len(lines),'sum incl copied log traces', [sum(v[i] for v in lines) for i in range(2,7)])
PY
 "$RT_STORE" put "$out/$arm/observations.tsv" "$arm-observations.tsv"
}
record() {
 local arm=$1
 shift
 run "$arm" "$@"
 trace "$arm"
}
git worktree add --quiet --detach "$scratch/base" "$base"
compose
python3 "$inputs/observer.py" head
python3 "$inputs/observer.py" control
prepare replacement "${labels[@]}" //packages/dispatch:e2e_cross_build_previous_transport
record replacement "${labels[@]}"
python3 "$inputs/observer.py" restore
record previous //packages/dispatch:e2e_cross_build_previous_transport
record current "${labels[@]}"
measure current
python3 "$inputs/observer.py" lazy
record local-seeds "${labels[@]}"
measure local-seeds
(
 cd "$scratch/base"
 python3 "$inputs/observer.py" base
 prepare baseline "${labels[@]}"
 record baseline "${labels[@]}"
 measure baseline
)
for arm in replacement previous current local-seeds baseline;do test "$(cat "$out/$arm/exit")" = 0;done
test "$(cat "$out/current/cost-exit")" = 0
