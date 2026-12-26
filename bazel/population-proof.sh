#!/usr/bin/env bash
set -uo pipefail
source bazel/full-suite.sh

out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
cache=$RUNNER_TEMP/population-cache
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
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--build_metadata=COMMIT_SHA=$head")
say() { printf 'PROOF %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/proof.txt"; }
store() { "$RT_STORE" put "$1" "$2" >/dev/null 2>&1 || true; }

say "head=$head base=$base"

"$bin/bazel" build "${common[@]}" //packages/dispatch:e2e_population >"$out/build.log" 2>&1
say "build e2e_population: exit $?"
store "$out/build.log" build.log
cp -L "$("$bin/bazel" info "${common[@]}" bazel-bin)/packages/dispatch/e2e_population.json" "$out/" 2>>"$out/build.log"
say "index: $(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(len(d["targets"]), "targets,", len(d["specs"]), "spec files,", sum(1 for s in d["specs"] if s["targets"]), "run,", sum(1 for s in d["specs"] if s["reason"]), "on demand")' "$out/e2e_population.json")"

query=("--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")
"$bin/bazel" query "${query[@]}" --output=label 'attr(tags, "[\[ ]browser[,\]]", tests(//packages/dispatch:all))' 2>"$out/query.err" | sort >"$out/browser-targets.txt"
"$bin/bazel" query "${query[@]}" --output=label 'tests(//packages/dispatch:e2e_all)' 2>>"$out/query.err" | sort >"$out/e2e-all.txt"
store "$out/query.err" query.err
python3 -c 'import json,sys; print("\n".join(sorted(t["label"] for t in json.load(open(sys.argv[1]))["targets"])))' "$out/e2e_population.json" >"$out/index-targets.txt"
say "browser-tagged targets $(wc -l <"$out/browser-targets.txt"), e2e_all $(wc -l <"$out/e2e-all.txt"), index $(wc -l <"$out/index-targets.txt")"
say "browser-tagged not in index: $(comm -23 "$out/browser-targets.txt" "$out/index-targets.txt" | tr '\n' ' ')"
say "index not browser-tagged: $(comm -13 "$out/browser-targets.txt" "$out/index-targets.txt" | tr '\n' ' ')"
say "e2e_all differs from index: $(diff "$out/e2e-all.txt" "$out/index-targets.txt" >/dev/null && echo no || echo yes)"

run_test() {
  local name=$1 status=0
  "$bin/bazel" test "${common[@]}" --nocache_test_results //packages/dispatch:spec_targets_test >"$out/$name.log" 2>&1 || status=$?
  say "$name: spec_targets_test exit $status"
  store "$out/$name.log" "$name.log"
}

run_test head-green

cp packages/dispatch/BUILD.bazel "$RUNNER_TEMP/BUILD.bazel.orig"
python3 - <<'PY'
from pathlib import Path
path = Path("packages/dispatch/BUILD.bazel")
text = path.read_text()
start = text.index("e2e_population(\n    name = \"e2e_population\",")
end = text.index("    specs = glob([\"e2e/**/*.e2e.ts\"]),", start)
path.write_text(text[:start] + "e2e_population(\n    name = \"e2e_population\",\n    on_demand = {},\n" + text[end:])
PY
run_test control-no-reason
cp "$RUNNER_TEMP/BUILD.bazel.orig" packages/dispatch/BUILD.bazel

python3 - <<'PY'
from pathlib import Path
path = Path("packages/dispatch/BUILD.bazel")
text = path.read_text()
rule = '''bun_script_test(
    name = "e2e_control_runs_no_spec",
    size = "small",
    command = ["e2e/layout-shard-run.sh"],
    data = [":e2e_harness_data"],
    directory = "packages/dispatch",
    tags = [
        "browser",
        "e2e-project:chromium",
        "manual",
    ],
)

'''
start = text.index("e2e_population(\n    name = \"e2e_population\",")
path.write_text(text[:start] + rule + text[start:])
PY
run_test control-target-no-spec
cp "$RUNNER_TEMP/BUILD.bazel.orig" packages/dispatch/BUILD.bazel

run_test head-green-again

say "inventory: running bazel/check-inventory.sh with LEGION_BASE_SHA=$base"
inventory=0
LEGION_BASE_SHA=$base LEGION_BASE_KIND=merged-range LEGION_BASE_SNAPSHOTS=$snapshots \
  bash bazel/check-inventory.sh >"$out/inventory.log" 2>&1 || inventory=$?
say "inventory: exit $inventory"
