#!/usr/bin/env bash
set -euo pipefail
inputs=$1
base=fc9b21dcf2acd42716bd8536388eea41b1db8a09
out=/work/mainwatch
scratch=$(mktemp -d "$RUNNER_TEMP/browser-population.XXXXXXXX")
mkdir -p "$out" "$scratch/bin"
exec > >(tee "$out/evidence.txt") 2>&1
test "$(git rev-parse HEAD)" = "$base"
source .github/scripts/ci-tools.sh
source bazel/full-suite.sh
ci_tools_fetch bazel "$scratch/bin/bazel"
ci_tools_fetch bazel-diff "$scratch/bin/bazel-diff"
chmod 755 "$scratch/bin/bazel" "$scratch/bin/bazel-diff"
export PATH="$scratch/bin:$PATH"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
snap=$scratch/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snap"
mapfile -t resources < <(full_suite_resource_args /sys/fs/cgroup)
test "${#resources[@]}" -gt 0
printf 'limits %s\n' "${resources[*]}"
repo=("--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request "--repo_env=LEGION_BASE_SNAPSHOTS=$snap")
common=(--config=ci --keep_going "${resources[@]}" "${repo[@]}" --test_timeout=60,300,900,4200 --nocache_test_results --test_output=errors)
bz() { "$scratch/bin/bazel" --host_jvm_args=-Xmx16g "$@"; }
run_index() {
  local arm=$1 expected=$2 rc=0
  bz test "${common[@]}" "--build_event_json_file=$out/$arm.bep" //packages/dispatch:spec_targets_test >"$out/$arm.log" 2>&1 || rc=$?
  echo "INDEX $arm exit=$rc"
  if [[ $rc != "$expected" ]]; then cat "$out/$arm.log"; return 1; fi
  if [[ $rc = 3 ]]; then grep -F "$3" "$out/$arm.log"; else grep -E 'spec_targets_test +PASSED' "$out/$arm.log"; fi
}
index_bzl=packages/dispatch/e2e/population.bzl
build_file=packages/dispatch/BUILD.bazel
apply_patch() {
  git apply "$1"
  git add -- "$build_file" "$index_bzl" packages/dispatch/e2e/README.md packages/dispatch/e2e/spec-targets.test.ts
}
git diff --exit-code -- packages/dispatch
apply_patch "$inputs/red.patch"
echo "NEGATIVE tree=$(git write-tree)"; test "$(git write-tree)" = cde0498b81500f2ac8d605e3769f40d8396b8f95
run_index missed-closures 3 '//packages/dispatch:e2e_cross_build_previous_compatibility'
apply_patch "$inputs/fix.patch"
tree=$(git write-tree)
test "$tree" = f10e16c19f47cd4f7563848714a6333ffdcaab28
echo "SOURCE base=$base integrated=$tree"
cp "$index_bzl" "$scratch/production.bzl"
cp "$build_file" "$scratch/production.build"
python3 - "$index_bzl" <<'PY'
from pathlib import Path
import sys
p=Path(sys.argv[1]); old='        if entry:\n            entries.append(entry)';text=p.read_text(); assert text.count(old)==1
p.write_text(text.replace(old, '        if entry and target != "e2e_multiprocess_dashboard_1":\n            entries.append(entry)'))
PY
run_index omitted-phase 3 '//packages/dispatch:e2e_multiprocess_dashboard_1'
cp "$scratch/production.bzl" "$index_bzl"
python3 - "$build_file" <<'PY'
from pathlib import Path
import sys
p=Path(sys.argv[1]); text=p.read_text(); start=text.index('    on_demand = {'); end=text.index('    specs = glob(["e2e/**/*.e2e.ts"]),',start)
p.write_text(text[:start]+'    on_demand = {},\n'+text[end:])
PY
run_index no-reason 3 'e2e/rewrite-instructions-pictures.e2e.ts'
cp "$scratch/production.build" "$build_file"
python3 - "$build_file" <<'PY'
from pathlib import Path
import sys
p=Path(sys.argv[1]); text=p.read_text(); s='    data = _SEALED_BROWSER_DATA + ["e2e/answer-parties.bus.e2e.ts"],'; assert text.count(s)==1
p.write_text(text.replace(s,'    data = _SEALED_BROWSER_DATA,'))
PY
run_index bus-dropped 3 '//packages/dispatch:e2e_chromium_bus'
grep -F 'e2e/answer-parties.bus.e2e.ts' "$out/bus-dropped.log"
cp "$scratch/production.build" "$build_file"
git diff --exit-code -- packages/dispatch
test "$(git write-tree)" = "$tree"
run_index candidate 0
bz build --config=ci "${resources[@]}" "${repo[@]}" //packages/dispatch:e2e_population
cp -L "$(bz info --config=ci "${repo[@]}" bazel-bin)/packages/dispatch/e2e_population.json" "$out/"
query() { bz query "${repo[@]}" --output=label "$2" >"$out/$1.txt"; test -s "$out/$1.txt"; }
query all 'tests(//packages/dispatch:e2e_all)'
query independent 'attr(tags, "[\[ ]browser[,\]]", tests(//packages/dispatch:all)) union attr(args, "dispatch-browser-built-inputs[.]sh", tests(//packages/dispatch:all))'
query release 'attr(tags, "release-comparison", tests(//packages/dispatch:all))'
query phases 'tests(//packages/dispatch:e2e_multiprocess)'
query small 'attr(size, "^small$", tests(//packages/dispatch:e2e_all))'
python3 - "$out" <<'PY'
import sys,json,pathlib
out=pathlib.Path(sys.argv[1]); data=json.loads((out/'e2e_population.json').read_text()); targets={t['label']:t for t in data['targets']};specs={s['spec']:s for s in data['specs']};assert targets and specs and len(targets)==len(data['targets']) and len(specs)==len(data['specs'])
for name in ('independent','all','release','phases','small'):
    labels=set((out/(name+'.txt')).read_text().splitlines());assert labels
    print(name,len(labels),'missing',sorted(labels-targets.keys()),'not in comparison',len(targets.keys()-labels));assert not labels-targets.keys()
    if name in ('all','independent'): assert set(targets)==labels,sorted(targets.keys()-labels)
    if name == 'release':
        assert all(targets[k]['specs']==['e2e/cross-build.multiprocess.e2e.ts'] and targets[k]['projects']==['chromium'] and targets[k]['stack']=='real' for k in labels)
    if name == 'phases': assert all(targets[k]['stack']=='real' and targets[k]['projects']==['chromium'] and all(f.endswith('.multiprocess.e2e.ts') for f in targets[k]['specs']) for k in labels)
files={str(f.relative_to('packages/dispatch')) for f in pathlib.Path('packages/dispatch/e2e').rglob('*.e2e.ts')};assert files==set(specs),files^set(specs)
for path,s in specs.items():assert set(s['targets'])=={k for k,t in targets.items() if path in t['specs']},path
print('targets',len(targets),'specs',len(files),'on demand',[s['spec'] for s in specs.values() if s['reason']])
PY
"$RT_STORE" put "$out/e2e_population.json" population.json
"$RT_STORE" put "$out/evidence.txt" controls.txt
rc=0
LEGION_BASE_SHA=$base LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS=$snap bash bazel/check-inventory.sh >"$out/inventory.log" 2>&1 || rc=$?
echo "inventory exit=$rc"; if ((rc)); then cat "$out/inventory.log"; fi
base_tree=$scratch/base
git worktree add --quiet --detach "$base_tree" "$base"
run_graph() {
 local tag=$1 from=$2 to=$3 before=$4 after=$5
 bazel-diff get-impacted-targets --startingHashes "$before" --finalHashes "$after" --targetType Rule --output "$out/$tag.patterns"
 test -s "$out/$tag.patterns"
 local shared rununder
 shared=$(python3 .github/scripts/ci-selection-inputs.py shared "$from" "$to")
 rununder=$(python3 .github/scripts/ci-selection-inputs.py run-under "$to")
 python3 - "$out" "$tag" "$shared" "$rununder" <<'PY'
import pathlib,sys
out=pathlib.Path(sys.argv[1]);tag,shared,under=sys.argv[2:];paths={s.lstrip('@') for s in (out/(tag+'.patterns')).read_text().splitlines()}
print('selection',tag,'patterns',len(paths),'shared',shared,'run-under',under);assert paths and not shared and under!='//...' and not paths.intersection(under.splitlines())
PY
 printf 'tests(set(%s)) intersect tests(//packages/dispatch:e2e_all)\n' "$(paste -sd ' ' "$out/$tag.patterns")" >"$scratch/$tag-query"
 bz query "${repo[@]}" --output=label --query_file="$scratch/$tag-query" >"$out/$tag-reached.txt"
 python3 - "$out" "$tag" <<'PY'
import sys,pathlib,json
out=pathlib.Path(sys.argv[1]);tag=sys.argv[2];labels=lambda name:set((out/(name+'.txt')).read_text().splitlines());reached=labels(tag+'-reached');small=labels('small');all=labels('all');assert reached and reached<=all
print(tag,'reached',len(reached),'of',len(all),'small',len(reached & small),'larger',len(reached-small),'multiprocess',len(reached & labels('phases')),'release',len(reached & labels('release')))
if tag=='one-spec':
    owners={t['label'] for t in json.loads((out/'e2e_population.json').read_text())['targets'] if 'e2e/signin.multiprocess.e2e.ts' in t['specs']};print('one-spec owners',sorted(owners),'misses',sorted(owners-reached),'graph extras',len(reached-owners));assert owners and owners<=reached
PY
}
commit=$(git -c user.name=verification -c user.email=verification@example.invalid commit-tree "$tree" -p "$base" -m 'private browser population verification')
makehash() { local path=$1 name=$2;shift 2;bazel-diff generate-hashes --workspacePath "$path" --bazelPath "$scratch/bin/bazel" --bazelStartupOptions=--batch --bazelStartupOptions=--host_jvm_args=-Xmx16g --bazelStartupOptions="--output_base=$scratch/$name-output" --bazelCommandOptions=--config=ci --partialGraph "$@" "$scratch/$name.json"; }
makehash "$base_tree" base
makehash "$PWD" head --baseHashes "$scratch/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum
run_graph change "$base" "$commit" "$scratch/base.json" "$scratch/head.json"
file=packages/dispatch/e2e/signin.multiprocess.e2e.ts
cp "$file" "$scratch/signin.original"
printf '\n// controlled test input edit\n' >>"$file"
git add -- "$file"
plant=$(git -c user.name=verification -c user.email=verification@example.invalid commit-tree "$(git write-tree)" -p "$commit" -m 'private one-spec control')
makehash "$PWD" edit --baseHashes "$scratch/head.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum
run_graph one-spec "$commit" "$plant" "$scratch/head.json" "$scratch/edit.json"
cp "$scratch/signin.original" "$file";git add -- "$file";test "$(git write-tree)" = "$tree"
"$RT_STORE" put "$out/evidence.txt" scope.txt
exit "$rc"
