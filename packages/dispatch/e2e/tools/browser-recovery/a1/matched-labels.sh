#!/usr/bin/env bash
set -uo pipefail
source bazel/full-suite.sh

labels_file=$1
jobs=$2
size_filter=${3:-}
out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
scratch=$(mktemp -d "$RUNNER_TEMP/matched.XXXXXX")
base_tree=$scratch/base
mkdir -p "$out" "$bin"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel"
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH
bash bazel/fetch-main-history.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts

say() { printf 'MATCHED %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/matched.txt"; }
store() { "$RT_STORE" put "$1" "$2" >/dev/null 2>&1 || true; }

repair=$(git log --format=%H --grep='^proof: carry the analyzer repair of #14338' -1)
change=$(git rev-parse "$repair~1")
base=${7:-$(git merge-base "$change" origin/main)}
say "change=$change repair=$repair base=$base labels=$labels_file jobs=$jobs size_filter=${size_filter:-none}"
git worktree add --quiet --detach "$base_tree" "$base"
git -C "$base_tree" cherry-pick --no-commit "$repair" >/dev/null 2>&1 || { say "repair does not apply at base"; exit 0; }
git -C "$base_tree" -c user.name=proof -c user.email=proof@example.invalid commit -q -m 'base with the repair'
cp -R node_modules "$base_tree/" 2>/dev/null || true
cp "$labels_file" "$scratch/labels.txt"
if [ -n "${4:-}" ]; then cp "$4" "$scratch/base-labels.txt"; else cp "$labels_file" "$scratch/base-labels.txt"; fi

snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
flags=(--config=ci "${resource_args[@]}" --keep_going --nocache_test_results "--jobs=$jobs"
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" --test_tag_filters=-manual)
[ -n "$size_filter" ] && flags+=("--test_size_filters=$size_filter")
[ -n "${5:-}" ] && flags+=("--runs_per_test=$5")
[ -n "${6:-}" ] && flags+=("--local_test_jobs=$6")

run() {
  local side=$1 tree=$2 labels=$3 status=0 start end
  start=$(date +%s)
  (cd "$tree" && "$bin/bazel" --output_base="$scratch/$side-output" --host_jvm_args=-Xmx16g test "${flags[@]}" \
    --target_pattern_file="$labels" --build_event_json_file="$out/$side-bep.json") >"$out/$side.log" 2>&1 || status=$?
  end=$(date +%s)
  say "$side: exit $status, wall $((end - start)) s"
  grep -E 'Executed [0-9]+ out of' "$out/$side.log" | tail -1 | while IFS= read -r l; do say "  $l"; done
  python3 - "$out/$side-bep.json" "$out/$side-results.tsv" <<'PY'
import json, sys
rows = {}
for line in open(sys.argv[1], errors="replace"):
    try:
        event = json.loads(line)
    except ValueError:
        continue
    result = event.get("testResult")
    ident = event.get("id", {}).get("testResult")
    if result and ident:
        label = ident["label"]
        passed, failed, longest = rows.get(label, (0, 0, 0))
        if result.get("status") == "PASSED":
            passed += 1
        else:
            failed += 1
        rows[label] = (passed, failed, max(longest, int(result.get("testAttemptDurationMillis") or 0)))
open(sys.argv[2], "w").write(
    "".join(f"{l}\t{p}\t{f}\t{ms / 1000:.1f}\n" for l, (p, f, ms) in sorted(rows.items()))
)
PY
  while IFS=$'\t' read -r l p f d; do say "  $side $l passed $p failed $f longest $d s"; done <"$out/$side-results.tsv"
  store "$out/$side-results.tsv" "$side-results.tsv"
  store "$out/$side.log" "$side.log"
  testlogs=$(cd "$tree" && "$bin/bazel" --output_base="$scratch/$side-output" info --config=ci bazel-testlogs 2>/dev/null)
  if [ -n "$testlogs" ] && [ -d "$testlogs/packages" ]; then
    (cd "$testlogs" && find packages \( -name test.log -o -name outputs.zip -o -name error-context.md \
      -o -name 'test-failed-*.png' -o -name '*.selection.jsonl' -o -name '*.ran.jsonl' \) -print0 |
      tar --null -czf "$out/$side-testlogs.tgz" -T -) && store "$out/$side-testlogs.tgz" "$side-testlogs.tgz"
  fi
  (cd "$tree" && "$bin/bazel" --output_base="$scratch/$side-output" shutdown) >/dev/null 2>&1
}

run head "$PWD" "$scratch/labels.txt"
run base "$base_tree" "$scratch/base-labels.txt"
store "$out/matched.txt" matched.txt
