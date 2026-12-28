#!/usr/bin/env bash
set -euo pipefail
inputs=$1
out=/work/mainwatch
mkdir -p "$out"
exec > >(tee "$out/summary.log") 2>&1
base=30c2a8b6c0f9d0bde3b824f70e1673efc7e5cebf
expected=6b894cdade44544f287909dd13ccfaa44eaaa22e
scratch=$(mktemp -d "$RUNNER_TEMP/browser-A1.XXXXXXXX")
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
flags=(--config=ci --keep_going "${resource_args[@]}" "${repo[@]}" --test_tag_filters=-manual --test_timeout=60,300,900,4200 --nocache_test_results --nozip_undeclared_test_outputs )
printf 'settings %s\n' "${flags[*]}"
bz() { bazel --host_jvm_args=-Xmx16g "$@"; }
run() {
 local arm=$1 start=$SECONDS code=0
 shift
 mkdir -p "$out/$arm"
 echo "ARM $arm $*"
 bz test "${flags[@]}" --build_metadata=COMMIT_SHA="$pin" --build_event_json_file="$out/$arm/bep.json" "$@" >"$out/$arm/bazel.log" 2>&1 || code=$?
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
 if ((code));then echo "failure in $arm" >>"$out/errors";fi
}

pin=$base
prefix=//packages/dispatch:
git apply "$inputs/a1.patch"
git add --pathspec-from-file="$inputs/a1.paths"
test "$(git write-tree)" = "$expected"
pin=66e85a8b38832101e1834e984e6e0561854d6054
printf 'verified source %s %s\n' "$pin" "$(git write-tree)"
git diff --exit-code -- packages/dispatch bazel/test-size-exceptions.tsv
# A matched startup control disables only the prebuilt archive for the same isolated target.
launcher=packages/dispatch/e2e/run-browser-shard.sh
cp "$launcher" "$scratch/production-launcher"
git show "$base:$launcher" >"$launcher"
control=$pin
pin="$base"
git add "$launcher"
echo "fresh-init source $(git write-tree)"
run fresh-init "${prefix}e2e_spec_inbox_threads"
pin=$control
cp "$scratch/production-launcher" "$launcher"
git add "$launcher"
git diff --exit-code -- packages/dispatch bazel/test-size-exceptions.tsv
test "$(git write-tree)" = "$expected"
run prebuilt "${prefix}e2e_spec_inbox_threads"
match=(activity ask_card_rewrite_instructions editor_flush_part_{1..3} reference_picker_part_{1..2})
recovered=(focus_after_landing_part_{1..2} held_focus_part_{1..2} inbox_threads_stub)
for n in "${!match[@]}";do match[n]="${prefix}e2e_spec_${match[n]}";done
for n in "${!recovered[@]}";do recovered[n]="${prefix}e2e_spec_${recovered[n]}";done
run match "${match[@]}"
run recovered "${recovered[@]}"
(
 git worktree add --quiet --detach "$scratch/idx" "$base"
 cd "$scratch/idx"
 git apply "$inputs/a1.patch"
 git add --pathspec-from-file="$inputs/a1.paths"
 test "$(git write-tree)" = "$expected"
index=packages/dispatch/e2e/population.bzl
build=packages/dispatch/BUILD.bazel
git apply "$inputs/index-v2.patch"
git add "$index" "$build" packages/dispatch/e2e/spec-targets.test.ts
cp "$build" "$scratch/positive.BUILD"
echo "private index composite $(git write-tree)"
python3 - "$build" <<'PY'
from pathlib import Path
import sys
p=Path(sys.argv[1]);s=p.read_text();anchor='    for target in _SPEC_TARGETS\n]';assert s.count(anchor)==1;p.write_text(s.replace(anchor,'    for target in _SPEC_TARGETS\n    if target["spec"] != "e2e/inbox-threads.e2e.ts"\n]').replace('tests = [":" + target["name"] for target in _SPEC_TARGETS],','tests = [":" + target["name"] for target in _SPEC_TARGETS if target["spec"] != "e2e/inbox-threads.e2e.ts"],'))
PY
status=0
bz test "${flags[@]}" //packages/dispatch:spec_targets_test >"$out/omitted.log" 2>&1 || status=$?
if [[ $status = 3 ]] && grep -F 'e2e/inbox-threads.e2e.ts' "$out/omitted.log";then echo 'CONTROL rejected omitted spec';else echo omitted >>"$out/errors";fi
cp "$scratch/positive.BUILD" "$build"
git diff --exit-code -- "$build"
run indexed //packages/dispatch:spec_targets_test
if bz build --config=ci "${resource_args[@]}" "${repo[@]}" //packages/dispatch:e2e_population >"$out/index.log" 2>&1;then
 cp -L "$(bz info --config=ci bazel-bin)/packages/dispatch/e2e_population.json" "$out/population.json"
 bz query "${repo[@]}" 'tests(//packages/dispatch:e2e_all)' >"$out/all.txt"
 bz query "${repo[@]}" 'tests(//packages/dispatch:e2e_multiprocess)' >"$out/multi.txt"
else echo index >>"$out/errors";fi
)
test "$(git write-tree)" = "$expected"
# First-load instrumentation stays outside both the delivery tree and the matched pair.
cp "$inputs/first-page-evidence.ts" packages/dispatch/e2e/
python3 - <<'PY'
from pathlib import Path
p=Path('packages/dispatch/e2e/test.ts');s=p.read_text();a='import { test as base } from "@playwright/test";';assert s.count(a)==1;p.write_text(s.replace(a,'import { evidenceTest as base } from "./first-page-evidence";'))
PY
git add packages/dispatch/e2e/{test,first-page-evidence}.ts
echo "instrumented source $(git write-tree)"
run load "${prefix}e2e_spec_inbox_threads"
python3 "$inputs/check-load.py" "$out/load" >"$out/load-window.log" 2>&1 || echo load-window >>"$out/errors"
cat "$out/load-window.log"
if [[ -s $out/population.json ]]; then
 for arm in fresh-init prebuilt match recovered; do
  python3 - "$out" "$arm" <<'PY'
import sys,json,pathlib
folder=pathlib.Path(sys.argv[1]);arm=sys.argv[2];pop=json.loads((folder/'population.json').read_text());labels={ev['id']['testResult']['label']for ev in map(json.loads,(folder/arm/'bep.json').read_text().splitlines())if 'testResult'in ev};assert labels
subset=[t for t in pop['targets']if t['label']in labels];assert len(subset)==len(labels)
(folder/(arm+'-sample.json')).write_text(json.dumps({'targets':subset,'specs':[s for s in pop['specs']if set(s['targets'])&labels]}))
PY
  rc=0
  (cd packages/dispatch && bun e2e/tools/lane-cost.ts --population "$out/$arm-sample.json" --records "$out/$arm" --start-budget real=5000,stub=2000 --overhead 0.15 --target-max 300 --json) >"$out/$arm-cost.json" 2>"$out/$arm-cost.log" || rc=$?
  echo "sampled startup $arm exit=$rc"
  if ((rc));then echo "sampled startup $arm $rc" >>"$out/errors";fi
 done
fi
if [[ -s $out/errors ]];then cat "$out/errors";exit 1;fi
