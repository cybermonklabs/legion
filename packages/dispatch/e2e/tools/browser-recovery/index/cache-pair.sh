#!/usr/bin/env bash
set -euo pipefail
inputs=$1
out=/work/mainwatch
base=fc9b21dcf2acd42716bd8536388eea41b1db8a09
scratch=$(mktemp -d "$RUNNER_TEMP/pair.XXXXXXXX")
mkdir -p "$out" "$scratch/bin" "$scratch/cache"
exec > >(tee "$out/evidence.txt") 2>&1
source .github/scripts/ci-tools.sh
source bazel/full-suite.sh
ci_tools_fetch bazel "$scratch/bin/bazel"
chmod 755 "$scratch/bin/bazel"
export PATH="$scratch/bin:$PATH"
test "$(git rev-parse HEAD)" = "$base"
git rev-parse HEAD >"$scratch/checked-out"
"$RT_STORE" put "$scratch/checked-out" checked-out.txt
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$scratch/snapshots"
mapfile -t resources < <(full_suite_resource_args /sys/fs/cgroup)
test "${#resources[@]}" -gt 0
flags=(--config=ci --keep_going "${resources[@]}" --test_size_filters=small --test_tag_filters=-manual --test_timeout=60,300,900,4200 --disk_cache="$scratch/cache" --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=LEGION_BASE_SNAPSHOTS="$scratch/snapshots" --build_metadata=COMMIT_SHA="$base")
python3 - "$inputs" "$out" <<'PY'
import sys,pathlib,json
inputs,out=map(pathlib.Path,sys.argv[1:]);index=json.loads((inputs/'population.json').read_text());specs={s['spec']:s['targets'] for s in index['specs']}; affected=specs['e2e/push-device.e2e.ts']; unrelated=specs['e2e/signin.multiprocess.e2e.ts'];assert len(affected)==3 and len(unrelated)==1 and set(affected).isdisjoint(unrelated);print('affected:',affected,'unrelated:',unrelated);(out/'labels.txt').write_text(''.join(label+'\n' for label in affected+unrelated))
PY
git apply "$inputs/candidate.patch"
git add -- packages/dispatch/BUILD.bazel packages/dispatch/e2e/README.md packages/dispatch/e2e/population.bzl packages/dispatch/e2e/spec-targets.test.ts
candidate=$(git write-tree)
test "$candidate" = f10e16c19f47cd4f7563848714a6333ffdcaab28
file=packages/dispatch/e2e/push-device.e2e.ts
test "$(git rev-parse :$file)" = f893e596ef36e0512e1423e223e9be2ea4742310
cp "$file" "$scratch/after"
git apply "$inputs/pr14484-reverse.patch"
git add -- "$file"
test "$(git rev-parse :$file)" = e34753e7d47aaef85e77ddb768b3959940d576d5
run() {
 local arm=$1 start=$SECONDS rc=0
 echo "$arm tree=$(git write-tree) source=$(git rev-parse :$file)"
 local bin=(bazel --output_base="$scratch/output-$arm" --host_jvm_args=-Xmx16g)
 "${bin[@]}" test "${flags[@]}" --target_pattern_file="$out/labels.txt" --build_event_json_file="$out/$arm.bep" >"$out/$arm.log" 2>&1 || rc=$?
 echo "$arm exit=$rc wall=$((SECONDS-start))s"
 "$RT_STORE" put "$out/$arm.log" "$arm.log"
 "$RT_STORE" put "$out/$arm.bep" "$arm.bep"
 grep -E '(Executed [0-9]|^//packages/dispatch:|ERROR: )' "$out/$arm.log" || true
 local logs
 logs=$("${bin[@]}" info --config=ci bazel-testlogs)
 while read -r label; do
   local name=${label##*:}
   if test -f "$logs/packages/dispatch/$name/test.log"; then cp -L "$logs/packages/dispatch/$name/test.log" "$out/$arm-$name.log"; fi
 done <"$out/labels.txt"
 "$RT_STORE" put "$out/$arm-e2e_full_shard_2188.log" "$arm-2188.log"
 "${bin[@]}" shutdown
}
run before
cp "$scratch/after" "$file"
git add -- "$file"
test "$(git write-tree)" = "$candidate"
run after
python3 - "$out" <<'PY'
import json,pathlib,sys
out=pathlib.Path(sys.argv[1]);expected=(out/'labels.txt').read_text().splitlines();assert len(expected)==4
for arm in ('before','after'):
    events=[json.loads(line) for line in (out/(arm+'.bep')).read_text().splitlines()]
    results={e['id']['testResult']['label']:e['testResult'] for e in events if 'testResult' in e}
    def judge(r):
        if set(r)!=set(expected):return 'UNKNOWN '+str(sorted(set(r)^set(expected)))
        return {l:(v['status'],v.get('cachedLocally',False) or v.get('executionInfo',{}).get('cachedRemotely',False),int(v['testAttemptDurationMillis'])) for l,v in r.items()}
    neg=judge({k:v for k,v in results.items() if k!=expected[-1]});print('dropped unrelated',neg);assert isinstance(neg,str) and expected[-1] in neg
    found=judge(results);print(arm,found);assert isinstance(found,dict)
    assert [k for k,v in found.items() if v[1]]==([] if arm=='before' else [expected[-1]])
    print('executed target ms',sum(v[2] for v in found.values() if not v[1]))
    failed={k:v[0] for k,v in found.items() if v[0]!='PASSED'}
    log=(out/(arm+'-e2e_full_shard_2188.log')).read_text(errors='replace')
    print('row', [s for s in log.splitlines() if 'push-device.e2e.ts:569:' in s or 'Shift+Tab reaches the box opened again' in s])
    assert 'push-device.e2e.ts:569:' in log
    if arm=='before':
        before_failures=failed
        before_log=log
    else:
        assert not failed and any('✓' in s and 'push-device.e2e.ts:569:' in s for s in log.splitlines())
assert before_failures=={'//packages/dispatch:e2e_full_shard_2188':'FAILED'},'the old focus failure did not reproduce on this composition'
assert 'Shift+Tab reaches the box opened again' in before_log
PY
