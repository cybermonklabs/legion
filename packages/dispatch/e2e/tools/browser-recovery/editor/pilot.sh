set -euo pipefail
out=/work/browser-phase-d57
scratch=$(mktemp -d "$RUNNER_TEMP/browser-phase-d57.XXXXXXXX")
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
source .github/scripts/ci-tools.sh
source bazel/full-suite.sh
ci_tools_fetch bazel "$scratch/bin/bazel"
chmod 755 "$scratch/bin/bazel"
export PATH="$scratch/bin:$PATH"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$scratch/snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
test "${#resource_args[@]}" -gt 0
flags=(--config=ci --keep_going "${resource_args[@]}" --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=LEGION_BASE_SNAPSHOTS="$scratch/snapshots" --test_tag_filters=-manual --test_timeout=60,300,900,4200 --nocache_test_results --nozip_undeclared_test_outputs)
unset DISPATCH_E2E_LAYOUT_SHARD
run() {
  local arm=$1 label=$2 status=0 logs name
  shift 2
  name=${label##*:}
  mkdir -p "$out/$arm/testlogs/packages/dispatch"
  printf '%s arm %s %s %s\n' "$EPOCHREALTIME" "$arm" "$label" "$*"
  bazel --host_jvm_args=-Xmx16g test "${flags[@]}" "$@" --build_metadata=COMMIT_SHA="$pin" --profile="$out/$arm/bazel-profile.gz" --build_event_json_file="$out/$arm/bep.json" "$label" >"$out/$arm/bazel.log" 2>&1 || status=$?
  printf '%s\n' "$status" > "$out/$arm/exit"
  printf '%s arm %s exit=%s\n' "$EPOCHREALTIME" "$arm" "$status"
  grep -E '^(ERROR: |//packages/|Executed )' "$out/$arm/bazel.log" || true
  logs=$(bazel --host_jvm_args=-Xmx16g info --config=ci bazel-testlogs)
  if [[ -d $logs/packages/dispatch/$name ]]; then
    cp -RL "$logs/packages/dispatch/$name" "$out/$arm/testlogs/packages/dispatch/"
  else
    printf '%s\t%s\n' "$arm" 'no test output directory' >> "$out/failures"
  fi
  if ((status)); then printf '%s\t%s\n' "$arm" "$status" >> "$out/failures"; fi
}

# Keep the stub on the sealed source, with neither the treatment nor the clocks added below.
prefix=//packages/dispatch:e2e_spec_
run stub "${prefix}inbox_threads_stub"
git diff --exit-code

python3 - <<'PY'
from pathlib import Path


def replace(path, before, after):
    text = path.read_text()
    if text.count(before) != 1:
        raise SystemExit(f"{path}: expected one anchor {before!r}")
    path.write_text(text.replace(before, after))


def shell_marker(file, before, phase):
    marker = f"printf 'browser phase %s {phase}\\n' \"$EPOCHREALTIME\"\n"
    replace(file, before, marker + before)


root = Path("packages/dispatch/e2e")
shell_marker(root / "run-browser-shard.sh", "unset GITHUB_WORKSPACE\n", "runner entry")
shell_marker(root / "tools/dispatch-browser-built-inputs.sh", "runfiles=${TEST_SRCDIR", "resolve built inputs")
suite = root / "tools/dispatch-browser-shard-suite.sh"
shell_marker(suite, "coproc BROWSER_PORTS", "reserve store ports")
shell_marker(suite, "weed server -s3", "start SeaweedFS")
shell_marker(suite, 'mkfifo "$RUNNER_TEMP/playwright.pipe"', "readiness done; prepare Playwright")
editor = root / "editor-flush.e2e.ts"
replace(editor, '  const document = await flushDocument("Flush two tabs notes");', '''  console.log(`browser phase ${Date.now() / 1000} two-tab callback starts`);
  const document = await flushDocument("Flush two tabs notes");
  console.log(`browser phase ${Date.now() / 1000} two-tab document fixture ready`);''')
replace(editor, "    const holdMs = 45_000;\n    await holdPersistence(document.id, holdMs);\n    const heldAt = Date.now();", '''    const holdMs = 45_000;
    console.log(`browser phase ${Date.now() / 1000} request the 45-second hold`);
    await holdPersistence(document.id, holdMs);
    const heldAt = Date.now();
    console.log(`browser phase ${heldAt / 1000} the hold request returned`);''')
PY
git diff --binary > "$out/timing-only.diff"
git diff --stat
run editor-original "${prefix}editor_flush_part_1"
run editor-deferred "${prefix}editor_flush_part_1" --test_env=DISPATCH_E2E_LAYOUT_SHARD=1
if [[ -s $out/failures ]]; then cat "$out/failures"; exit 1; fi
