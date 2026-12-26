#!/usr/bin/env bash
set -uo pipefail
out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
mkdir -p "$out" "$bin"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel"
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH
bash bazel/fetch-main-history.sh
base=$(git merge-base HEAD origin/main)
snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
query=("--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")
"$bin/bazel" query "${query[@]}" --output=build 'kind(".*_test rule", //packages/dispatch:all)' >"$out/targets.build" 2>"$out/query.err"
printf 'GROUPSPECS lines=%s err=%s\n' "$(wc -l <"$out/targets.build")" "$(wc -l <"$out/query.err")"
"$RT_STORE" put "$out/targets.build" targets.build
"$RT_STORE" put "$out/query.err" query.err
