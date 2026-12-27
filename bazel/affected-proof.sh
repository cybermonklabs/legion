#!/usr/bin/env bash
set -uo pipefail
source bazel/full-suite.sh

out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
scratch=$(mktemp -d "$RUNNER_TEMP/affected.XXXXXX")
base_tree=$scratch/base
mkdir -p "$out" "$bin"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel"
ci_tools_fetch bazel-diff "$bin/bazel-diff"
chmod 755 "$bin/bazel" "$bin/bazel-diff"
export PATH=$bin:$PATH
bash bazel/fetch-main-history.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts

say() { printf 'AFFECTED %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/affected.txt"; }
store() { "$RT_STORE" put "$1" "$2" >/dev/null 2>&1 || true; }

head=$(git rev-parse HEAD)
repair=$(git log --format=%H --grep='^proof: carry the analyzer repair of #14338' -1)
change=$(git rev-parse "$repair~1")
base=$(git merge-base "$change" origin/main)
say "proof head=$head change head=$change repair commit=$repair base=$base"
[ -n "$repair" ] || { say "no repair commit found: stop"; exit 0; }

git worktree add --quiet --detach "$base_tree" "$base"
git -C "$base_tree" cherry-pick --no-commit "$repair" >"$out/base-repair.log" 2>&1 || {
  say "the repair does not apply to the base: stop"; store "$out/base-repair.log" base-repair.log; exit 0; }
git -C "$base_tree" -c user.name=proof -c user.email=proof@example.invalid commit -q -m 'base with the repair'
cp -R node_modules "$base_tree/" 2>/dev/null || true

snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
flags=(--config=ci --skip_incompatible_explicit_targets "${resource_args[@]}"
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--build_metadata=COMMIT_SHA=$change")
query_flags=("--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")

selected=$out/affected-targets.txt
shared=$(python3 .github/scripts/ci-selection-inputs.py shared "$base" "$change")
if [ -n "$shared" ]; then
  say "a shared input changed ($shared): every target is affected"
  printf '//...\n' >"$selected"
else
  bazel-diff generate-hashes --workspacePath "$base_tree" --bazelPath "$bin/bazel" \
    --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$scratch/base-hash-output" \
    --partialGraph "$scratch/base.json" >"$out/hash-base.log" 2>&1
  bazel-diff generate-hashes --workspacePath "$PWD" --bazelPath "$bin/bazel" \
    --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$scratch/head-hash-output" \
    --partialGraph --baseHashes "$scratch/base.json" \
    --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "$scratch/head.json" >"$out/hash-head.log" 2>&1
  bazel-diff get-impacted-targets --startingHashes "$scratch/base.json" --finalHashes "$scratch/head.json" \
    --targetType Rule --output "$selected" >"$out/impacted.log" 2>&1
  run_under=$(python3 .github/scripts/ci-selection-inputs.py run-under "$change")
  if [ -n "$run_under" ] && sed -E 's/^@@?//' "$selected" | grep -qxF "$run_under"; then
    say "the --run_under program changed: every target is affected"
    printf '//...\n' >"$selected"
  fi
fi
grep -v ':proof_' "$selected" >"$scratch/s" && mv "$scratch/s" "$selected"
say "selected $(wc -l <"$selected") affected target patterns"
store "$selected" affected-targets.txt

in_head() { "$bin/bazel" --output_base="$scratch/head-output" --host_jvm_args=-Xmx16g "$@"; }
in_base() { (cd "$base_tree" && "$bin/bazel" --output_base="$scratch/base-output" --host_jvm_args=-Xmx16g "$@"); }

in_head query "${query_flags[@]}" --output=label \
  "tests(set($(paste -sd ' ' "$selected"))) except attr(tags, manual, tests(set($(paste -sd ' ' "$selected"))))" \
  2>/dev/null | sort >"$out/selected-tests.txt" || true
say "affected tests in the selection: $(wc -l <"$out/selected-tests.txt")"
store "$out/selected-tests.txt" selected-tests.txt

status=0
in_head test "${flags[@]}" --target_pattern_file="$selected" --build_tests_only --keep_going \
  --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200 \
  --build_event_json_file="$out/head-bep.json" >"$out/head-test.log" 2>&1 || status=$?
say "head: bazel test exit $status"
grep -E 'Executed [0-9]+ out of' "$out/head-test.log" | tail -1 | while IFS= read -r l; do say "  $l"; done
python3 - "$out/head-bep.json" "$out/head-failed.txt" "$out/head-results.tsv" <<'PY'
import json, sys
results = {}
for line in open(sys.argv[1], errors="replace"):
    try:
        event = json.loads(line)
    except ValueError:
        continue
    summary = event.get("testSummary")
    ident = event.get("id", {}).get("testSummary")
    if summary and ident:
        results[ident["label"]] = summary.get("overallStatus", "NO_STATUS")
    aborted = event.get("aborted")
    target = event.get("id", {}).get("targetCompleted") or event.get("id", {}).get("configuredLabel")
    if aborted and target and target.get("label"):
        results.setdefault(target["label"], "BUILD_FAILED")
    completed = event.get("completed")
    if completed is not None and completed.get("success") is False:
        label = event.get("id", {}).get("targetCompleted", {}).get("label")
        if label:
            results.setdefault(label, "BUILD_FAILED")
failed = sorted(label for label, state in results.items() if state not in ("PASSED", "FLAKY"))
open(sys.argv[2], "w").write("".join(label + "\n" for label in failed))
open(sys.argv[3], "w").write("".join(f"{label}\t{state}\n" for label, state in sorted(results.items())))
PY
say "head: $(wc -l <"$out/head-results.tsv") results, $(wc -l <"$out/head-failed.txt") not passed"
store "$out/head-bep.json" head-bep.json
store "$out/head-results.tsv" head-results.tsv
store "$out/head-failed.txt" head-failed.txt
store "$out/head-test.log" head-test.log
in_head shutdown

cut -f1 "$out/head-results.tsv" >"$scratch/head-labels.txt"
in_base query "${query_flags[@]}" --keep_going --output=label "set($(paste -sd ' ' "$scratch/head-labels.txt"))" \
  2>"$out/base-query.err" | sort >"$out/base-labels.txt" || true
say "base: $(wc -l <"$out/base-labels.txt") of the head's $(wc -l <"$scratch/head-labels.txt") tested labels exist at the base"
base_status=0
in_base test "${flags[@]}" --target_pattern_file="$out/base-labels.txt" --build_tests_only --keep_going \
  --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200 \
  --build_event_json_file="$out/base-bep.json" >"$out/base-test.log" 2>&1 || base_status=$?
say "base (with the repair), the head's whole tested set: bazel test exit $base_status"
grep -E 'Executed [0-9]+ out of' "$out/base-test.log" | tail -1 | while IFS= read -r l; do say "  $l"; done
python3 - "$out/head-results.tsv" "$out/base-bep.json" "$out/comparison.tsv" <<'PY'
import collections, json, sys
head = dict(line.rstrip("\n").split("\t") for line in open(sys.argv[1]) if line.strip())
base = {}
for line in open(sys.argv[2], errors="replace"):
    try:
        event = json.loads(line)
    except ValueError:
        continue
    summary = event.get("testSummary")
    ident = event.get("id", {}).get("testSummary")
    if summary and ident:
        base[ident["label"]] = summary.get("overallStatus", "NO_STATUS")
ok = ("PASSED", "FLAKY")
counts = collections.Counter()
rows = []
for label, state in sorted(head.items()):
    other = base.get(label)
    if other is None:
        verdict = "no base counterpart"
    elif state in ok and other in ok:
        verdict = "both pass"
    elif state not in ok and other not in ok:
        verdict = "both fail"
    elif state not in ok:
        verdict = "head only"
    else:
        verdict = "base only"
    counts[verdict] += 1
    rows.append(f"{label}\t{state}\t{other or '-'}\t{verdict}\n")
open(sys.argv[3], "w").write("".join(rows))
print(" ".join(f"{name}={count}" for name, count in sorted(counts.items())))
PY
while IFS=$'\t' read -r label state other verdict; do
  case $verdict in "both pass") ;; *) say "  $verdict: $label head=$state base=$other" ;; esac
done <"$out/comparison.tsv"
say "comparison: $(cut -f4 "$out/comparison.tsv" | sort | uniq -c | paste -sd ' ')"
store "$out/comparison.tsv" comparison.tsv
store "$out/base-bep.json" base-bep.json
store "$out/base-test.log" base-test.log
store "$out/affected.txt" affected.txt
