#!/usr/bin/env bash
set -euo pipefail
inputs=$1
out=/work/mainwatch
base=6aad29e32c440c9bcfb50eaf155a82f9d375d913
mkdir -p "$out"
test "$(git rev-parse HEAD)" = "$base"
git apply "$inputs/b0-fixed.patch"
git add --pathspec-from-file="$inputs/paths"
echo "base=$base tree=$(git write-tree)"
test "$(git write-tree)" = e242c2bee817c19d2a78add409a997916e222a01
scratch=$(mktemp -d "$RUNNER_TEMP/selection.XXXXXXXX")
mkdir -p "$scratch/bin" "$scratch/conf"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$scratch/bin/bazel"
ci_tools_fetch bazel-diff "$scratch/bin/bazel-diff"
chmod 755 "$scratch/bin/bazel" "$scratch/bin/bazel-diff"
export PATH="$scratch/bin:$PATH"
base_tree=$scratch/base
git worktree add --quiet --detach "$base_tree" "$base"
commit=$(git -c user.name=verification -c user.email=verification@example.invalid commit-tree "$(git write-tree)" -p "$base" -m 'private B0 selector probe')
HOME="$scratch/conf" TESTED_SHA="$commit" bash .github/actions/setup-bazel/home-rc.sh
exec > >(tee "$out/selection.log") 2>&1
makehash() { local path=$1 name=$2;shift 2;bazel-diff generate-hashes --workspacePath "$path" --bazelPath "$scratch/bin/bazel" --bazelStartupOptions=--batch --bazelStartupOptions="--bazelrc=$scratch/conf/.bazelrc" --bazelStartupOptions=--host_jvm_args=-Xmx16g --bazelStartupOptions="--output_base=$scratch/$name-output" --bazelCommandOptions=--config=ci --partialGraph "$@" "$scratch/$name.json"; }
makehash "$base_tree" base
makehash "$PWD" head --baseHashes "$scratch/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum
bazel-diff get-impacted-targets --startingHashes "$scratch/base.json" --finalHashes "$scratch/head.json" --targetType Rule --output "$out/selected.txt"
shared=$(python3 .github/scripts/ci-selection-inputs.py shared "$base" "$commit")
rununder=$(python3 .github/scripts/ci-selection-inputs.py run-under "$commit")
python3 - "$out" "$shared" "$rununder" <<'PY'
import pathlib,sys
out=pathlib.Path(sys.argv[1]);labels=[s.lstrip('@') for s in (out/'selected.txt').read_text().splitlines()];assert labels;print('patterns',len(labels),'shared',sys.argv[2],'run-under',sys.argv[3]);assert not sys.argv[2] and sys.argv[3]!='//...' and not set(labels).intersection(sys.argv[3].splitlines())
sel='tests(set('+' '.join(labels)+'))'; alltests=sel+' except attr(tags, "[\\[ ]manual[,\\]]", '+sel+')'; (out/'eligible.query').write_text(alltests+'\n');(out/'small.query').write_text('attr(size, "^small$", '+alltests+')\n')
PY
bz() { bazel --bazelrc="$scratch/conf/.bazelrc" --host_jvm_args=-Xmx16g query --config=ci --output=label "$@"; }
for name in eligible small;do bz --query_file="$out/$name.query" >"$out/$name.labels";done
bz 'tests(//packages/dispatch:e2e_multiprocess)' >"$out/mp.labels"
bz 'attr(tags, "release-comparison", tests(//packages/dispatch:all))' >"$out/previous.labels"
bz 'attr(tags, "[\[ ]browser[,\]]", tests(//packages/dispatch:all)) union attr(args, "dispatch-browser-built-inputs[.]sh", tests(//packages/dispatch:all))' >"$out/browser.labels"
bz 'attr(size, "^small$", tests(//packages/dispatch:all))' >"$out/small-package.labels"
bz 'tests(//packages/dispatch:e2e_full_suite)' >"$out/groups.labels"
bz 'labels(data, //packages/dispatch:e2e_full_shard_1084)' >"$out/new-data.labels"
bz 'labels(specs, //packages/dispatch:e2e_real_1084_closure)' >"$out/new-spec.labels"
python3 - "$out" <<'PY'
import pathlib,sys
root=pathlib.Path(sys.argv[1]); read=lambda tag:set((root/(tag+'.labels')).read_text().splitlines()); alltests=read('eligible');sm=read('small');browser=read('browser');phases=read('mp');prev=read('previous');groups=read('groups');expected=read('small-package')&browser
for arm in ('mp','previous','groups','browser'):
 s=read(arm);assert s;print(arm,len(s),'reached',len(s&alltests),'small',len(s&sm),'not reached',sorted(s-alltests))
print('non-manual',len(alltests),'small',len(sm),'larger',len(alltests-sm));print('block-state roots',read('new-spec'))
assert read('new-spec')=={'//packages/dispatch:e2e/block-state.e2e.ts'} and '//packages/dispatch:e2e_real_1084_closure' in read('new-data')
assert '//packages/dispatch:e2e_full_shard_1084' in sm & groups and '//packages/dispatch:browser_cost_tools_test' in sm
assert '//packages/dispatch:e2e_multiprocess_witness' in alltests-sm
missing=phases-(sm-{min(phases)});print('omission control',sorted(missing)); assert missing=={min(phases)} and phases|prev<=sm
assert sm&browser==expected&alltests and browser>=groups and sm<=alltests
PY
