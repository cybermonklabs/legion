#!/usr/bin/env bash
set -euo pipefail
inputs=$1
out=/work/mainwatch
bin=$RUNNER_TEMP/query-bin
mkdir -p "$out" "$bin"
base=a057097bed66438325c4e9991dcf11f8adb06c8d
test "$(git rev-parse HEAD)" = 54a6dda1228271c42fd86abeb7c8baeb370544ee
git rev-parse HEAD HEAD^{tree}
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel"
chmod 755 "$bin/bazel"
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$RUNNER_TEMP/snapshots"
query() {
  "$bin/bazel" --host_jvm_args=-Xmx16g query --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=LEGION_BASE_SNAPSHOTS="$RUNNER_TEMP/snapshots" --output=label --query_file="$inputs/$1.query" >"$out/$1.labels"
  test -s "$out/$1.labels"
}
query selected
query small
query phases
query witness
python3 - "$out" "$inputs" <<'PY'
import pathlib,sys
out,inputs=map(pathlib.Path,sys.argv[1:]); labels=lambda k:set((out/(k+'.labels')).read_text().splitlines());tests=labels('selected');small=labels('small');phases=labels('phases');witness=labels('witness');events=set((inputs/'executed.txt').read_text().splitlines());assert tests and small and phases and witness and events
print('all sizes',len(tests),'small',len(small),'BEP',len(events),'multiprocess',len(phases),'witness',sorted(witness))
print('selected small without result',sorted(small-events));print('result not selected small',sorted(events-small));print('multiprocess outside small',sorted(phases-small))
print('witness: selected',sorted(witness&tests),'small',sorted(witness&small))
assert phases<=small and phases<=events and witness<=tests and not witness&small
first=min(phases); missing=small-(events-{first});assert first in missing;print('control detected missing TestResult',first)
assert small==events
PY
