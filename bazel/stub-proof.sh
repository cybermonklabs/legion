#!/usr/bin/env bash
set -uo pipefail
source bazel/full-suite.sh

out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
cache=$RUNNER_TEMP/stub-cache
mkdir -p "$out" "$bin" "$cache"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel"
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH
bash bazel/fetch-main-history.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
head=$(git rev-parse HEAD)
base=$(git merge-base HEAD origin/main)
snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
common=(--config=ci --keep_going "${resource_args[@]}" "--disk_cache=$cache"
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--build_metadata=COMMIT_SHA=$head")
say() { printf 'STUB %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/stub.txt"; }
store() { "$RT_STORE" put "$1" "$2" >/dev/null 2>&1 || true; }
say "head=$head base=$base"
status=0
if [ "${STUB_PROOF_SHARD:-1}" = 1 ]; then
  "$bin/bazel" test "${common[@]}" --nocache_test_results \
    //packages/dispatch:e2e_full_shard_3001 >"$out/shard.log" 2>&1 || status=$?
  say "e2e_full_shard_3001 with the tab rows aligned: exit $status"
  store "$out/shard.log" shard.log
fi

query=("--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")
"$bin/bazel" query "${query[@]}" --output=label \
  'rdeps(//packages/dispatch:all, //packages/dispatch:e2e/dispatch-browser-ports.py)' \
  2>"$out/select.err" | sort >"$out/ports-readers.txt"
say "targets that take the loopback port helper: $(wc -l <"$out/ports-readers.txt")"
say "  stub targets among them: $(grep -cE ':e2e_stub_|:e2e_full_shard_3' "$out/ports-readers.txt" || true)"
store "$out/ports-readers.txt" ports-readers.txt
store "$out/select.err" select.err

"$bin/bazel" build "${common[@]}" //packages/dispatch:web_dist >"$out/web-dist.log" 2>&1
say "web_dist build: exit $?"
dist=$("$bin/bazel" info "${common[@]}" bazel-bin 2>/dev/null)/packages/dispatch/web_dist
say "web dist: $dist, index.html $( [ -f "$dist/index.html" ] && echo present || echo missing)"
cd packages/dispatch
bun run build:contracts >"$out/contracts.log" 2>&1
say "build:contracts: exit $?"
DISPATCH_E2E_WEB_DIST=$dist bash e2e/stub-shutdown-probe.sh "$out/probe" >"$out/shutdown.log" 2>&1
cd - >/dev/null
while IFS= read -r line; do say "$line"; done < <(grep '^PROBE' "$out/shutdown.log")
store "$out/shutdown.log" shutdown.log
store "$out/stub.txt" stub.txt
