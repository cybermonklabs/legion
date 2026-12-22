#!/usr/bin/env bash
set -euo pipefail
ref=$1
shift
[[ $ref =~ ^[0-9a-f]{40}$ && $# -gt 0 ]]
work=$(mktemp -d "$PWD/.hosted.XXXXXXXX")
root=$work/src
origin=$(git remote get-url origin)
git init -q "$root"
git -C "$root" fetch -q --depth=1 "$origin" "$ref"
git -C "$root" checkout -q --detach FETCH_HEAD
cd "$root"
[[ $(git rev-parse HEAD) == "$ref" ]]
echo "proof commit $ref tree $(git rev-parse 'HEAD^{tree}') targets $#"
for name in "$@"; do [[ $name =~ ^//scripts:[a-z0-9_]+_test$ ]]; done
curl -fsSL --retry 2 https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 -o "$work/bazel"
echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $work/bazel" | sha256sum -c -
chmod +x "$work/bazel"
bun install --frozen-lockfile --ignore-scripts
status=0
"$work/bazel" test --config=ci --nocache_test_results --build_metadata="COMMIT_SHA=$ref" --build_event_json_file="$work/tests.json" "$@" || status=$?
python3 - "$work/tests.json" "$@" <<'PY'
import json,sys
results={}
for line in open(sys.argv[1]):
    event=json.loads(line)
    key=event['id'].get('testSummary')
    if key:
        result=event['testSummary']
        results[key['label']]=result['overallStatus']
        print(key['label'],result['overallStatus'],result.get('totalRunDurationMillis','?'),'ms')
for label in sys.argv[2:]:
    if results.get(label) != 'PASSED':
        sys.exit(label+' '+results.get(label,'UNKNOWN'))
if len(results) != len(sys.argv[2:]):
    sys.exit('test count differs from the requested list')
PY
exit "$status"
