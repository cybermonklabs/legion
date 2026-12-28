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

prefix=//packages/dispatch:e2e_spec_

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
replace(suite, "store=\nreadiness=\n", "store=\nstore_filer=\nstore_s3=\nreadiness=\n")
replace(
    suite,
    '''store_ports=(-master.port="$master" -master.port.grpc="$master_grpc"
  -filer.port="$filer" -filer.port.grpc="$filer_grpc"
  -volume.port="$volume" -volume.port.grpc="$volume_grpc"
  -s3.port="$s3" -s3.port.grpc="$s3_grpc")
''',
    "",
)
replace(
    suite,
    '''weed server -s3 -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 "${store_ports[@]}" \\
  -filer.localSocket="$RUNNER_TEMP/filer.sock" -s3.localSocket="$RUNNER_TEMP/s3.sock" \\
  -volume.max=0 -master.volumeSizeLimitMB=128 \\
  -master.raftHashicorp -master.raftBootstrap -filer.collection="$filer_collection" \\
  > "$RUNNER_TEMP/weed.log" 2>&1 &
store=$!
''',
    '''weed server -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 \\
  -master.port="$master" -master.port.grpc="$master_grpc" \\
  -volume.port="$volume" -volume.port.grpc="$volume_grpc" -volume.max=0 \\
  -master.volumeSizeLimitMB=128 -master.raftHashicorp -master.raftBootstrap \\
  >> "$RUNNER_TEMP/weed.log" 2>&1 &
store=$!

store_deadline=$((SECONDS + 180))
wait_for_store_part() {
  local pid=$1 phase=$2 url=$3
  until wget --no-proxy --timeout=1 --tries=1 -q -O /dev/null "$url"; do
    if [ -z "$(proc_start "$pid")" ] || ((SECONDS >= store_deadline)); then
      printf '::error::SeaweedFS %s did not become ready\\n' "$phase"
      cat "$RUNNER_TEMP/weed.log"
      return 1
    fi
    sleep 0.05
  done
  printf 'browser phase %s SeaweedFS %s ready\\n' "$EPOCHREALTIME" "$phase"
}

# The filer sleeps seven seconds if its first master configuration request is refused.
wait_for_store_part "$store" master "http://127.0.0.1:$master/cluster/healthz"
weed filer -ip=127.0.0.1 -master="127.0.0.1:$master.$master_grpc" \\
  -port="$filer" -port.grpc="$filer_grpc" -localSocket="$RUNNER_TEMP/filer.sock" \\
  -defaultStoreDir="$RUNNER_TEMP/weed" -collection="$filer_collection" \\
  -dirListLimit=1000 -concurrentUploadLimitMB=64 >>"$RUNNER_TEMP/weed.log" 2>&1 &
store_filer=$!
wait_for_store_part "$store_filer" filer "http://127.0.0.1:$filer/healthz"
weed s3 -ip.bind=127.0.0.1 -filer="127.0.0.1:$filer.$filer_grpc" \\
  -port="$s3" -port.grpc="$s3_grpc" -localSocket="$RUNNER_TEMP/s3.sock" \\
  -localFilerSocket="$RUNNER_TEMP/filer.sock" >>"$RUNNER_TEMP/weed.log" 2>&1 &
store_s3=$!
''',
)
replace(
    suite,
    '  wait -n -p ready_ended "$readiness" "$ready_bound" || ready_status=$?',
    '  wait -n -p ready_ended "$readiness" "$ready_bound" "$store" "$store_filer" "$store_s3" || ready_status=$?',
)
replace(
    suite,
    '''elif [ "${ready_ended-}" = "$readiness" ]; then
  readiness=
fi''',
    '''elif [ "${ready_ended-}" = "$readiness" ]; then
  readiness=
else
  echo "::error::a SeaweedFS process exited during file-store readiness"
  cat "$RUNNER_TEMP/weed.log"
  exit 1
fi''',
)
replace(
    suite,
    '''    elif [ -z "$(proc_start "$store")" ]; then''',
    '''    elif [ -z "$(proc_start "$store")" ] || [ -z "$(proc_start "$store_filer")" ] ||
      [ -z "$(proc_start "$store_s3")" ]; then''',
)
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
git diff --binary > "$out/staged-store.diff"
git diff --stat
run editor-staged "${prefix}editor_flush_part_1" --test_env=DISPATCH_E2E_LAYOUT_SHARD=1
run editor-staged-repeat "${prefix}editor_flush_part_1" --test_env=DISPATCH_E2E_LAYOUT_SHARD=1
if [[ -s $out/failures ]]; then cat "$out/failures"; exit 1; fi
