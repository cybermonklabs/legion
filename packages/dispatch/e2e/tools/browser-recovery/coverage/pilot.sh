set -euo pipefail
out=/work/browser-selection-d57
scratch=$(mktemp -d "$RUNNER_TEMP/browser-selection-d57.XXXXXXXX")
mkdir -p "$out" "$scratch/bin" "$scratch/input"
exec > >(tee "$out/summary.log") 2>&1
base=30c2a8b6c0f9d0bde3b824f70e1673efc7e5cebf
pin=66e85a8b38832101e1834e984e6e0561854d6054
expected=6b894cdade44544f287909dd13ccfaa44eaaa22e
test "$(git rev-parse HEAD)" = "$base"
tar -xzf "$RT_INPUTS/proof.tar.gz" -C "$scratch/input" a1.patch a1.paths
git apply "$scratch/input/a1.patch"
git add --pathspec-from-file="$scratch/input/a1.paths"
test "$(git write-tree)" = "$expected"
git diff --exit-code
echo "verified source $pin $expected"
source .github/scripts/ci-tools.sh
source bazel/full-suite.sh
ci_tools_fetch bazel "$scratch/bin/bazel"
chmod 755 "$scratch/bin/bazel"
export PATH="$scratch/bin:$PATH"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$scratch/snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
test "${#resource_args[@]}" -gt 0
flags=(--config=ci --keep_going "${resource_args[@]}" --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=LEGION_BASE_SNAPSHOTS="$scratch/snapshots" --test_tag_filters=-manual --test_timeout=60,300,900,4200 --nocache_test_results --nozip_undeclared_test_outputs --test_env=DISPATCH_E2E_LAYOUT_SHARD=1)
printf 'settings %s\n' "${flags[*]}"
for value in cpu.max cpu.stat cpu.pressure io.stat io.pressure memory.events; do
  if [[ -r /sys/fs/cgroup/$value ]]; then cp "/sys/fs/cgroup/$value" "$out/before.$value"; fi
done
run() {
  local arm=$1 status=0 logs label
  shift
  mkdir -p "$out/$arm/testlogs/packages/dispatch"
  echo "ARM $arm $*"
  bazel --host_jvm_args=-Xmx16g test "${flags[@]}" --build_metadata=COMMIT_SHA="$pin" --build_event_json_file="$out/$arm/bep.json" "$@" >"$out/$arm/bazel.log" 2>&1 || status=$?
  printf '%s\n' "$status" > "$out/$arm/exit"
  echo "$arm exit=$status"
  grep -E '^(ERROR: |//packages/|Executed )' "$out/$arm/bazel.log" || true
  logs=$(bazel --host_jvm_args=-Xmx16g info --config=ci bazel-testlogs)
  for label in "$@"; do
    name=${label##*:}
    if [[ -d $logs/packages/dispatch/$name ]]; then
      cp -RL "$logs/packages/dispatch/$name" "$out/$arm/testlogs/packages/dispatch/"
    fi
  done
  if ((status)); then printf '%s\t%s\n' "$arm" "$status" >> "$out/failures"; fi
}
prefix=//packages/dispatch:e2e_spec_
run match "${prefix}activity" "${prefix}ask_card_rewrite_instructions" "${prefix}editor_flush_part_1" "${prefix}editor_flush_part_2" "${prefix}editor_flush_part_3" "${prefix}reference_picker_part_1" "${prefix}reference_picker_part_2"
run recovered "${prefix}focus_after_landing_part_1" "${prefix}focus_after_landing_part_2" "${prefix}held_focus_part_1" "${prefix}held_focus_part_2" "${prefix}inbox_threads_stub"
for value in cpu.max cpu.stat cpu.pressure io.stat io.pressure memory.events; do
  if [[ -r /sys/fs/cgroup/$value ]]; then cp "/sys/fs/cgroup/$value" "$out/after.$value"; fi
done
if [[ -s $out/failures ]]; then cat "$out/failures"; exit 1; fi
