set -euo pipefail
printf 'N3_HEAD=%s\n' "$(git rev-parse HEAD)"
scratch=$(mktemp -d "$TMPDIR/n3-data.XXXXXX")
. .github/scripts/ci-tools.sh
test "$(ci_tools_field bazel version)" = "$(tr -d '[:space:]' < .bazelversion)"
ci_tools_fetch bazel "$scratch/bazel"
chmod +x "$scratch/bazel"
args=(test --lockfile_mode=error --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 --spawn_strategy=processwrapper-sandbox --strategy=TestRunner=processwrapper-sandbox --nocache_test_results --test_output=all --test_timeout=300 --test_arg=-test.v '--test_arg=-test.run=^(TestNoReaderBypassesTheSettingsTable|TestARowWithoutItsReadSiteFindsTheRead|TestTheGuardSeesAReadUnderAnyImportName)$' //packages/envoy/internal/textcheck:textcheck_test)
run_case() {
  local name=$1
  local tree=$scratch/$name
  mkdir "$tree"
  git archive --format=tar HEAD | tar -x -C "$tree"
  shift
  (cd "$tree" && "$@")
  set +e
  (cd "$tree" && "$scratch/bazel" --output_user_root="$scratch/user-$name" --output_base="$scratch/base-$name" --host_jvm_args=-Xmx1536m "${args[@]}") >"$scratch/$name.log" 2>&1
  local code=$?
  set -e
  (cd "$tree" && "$scratch/bazel" --output_user_root="$scratch/user-$name" --output_base="$scratch/base-$name" shutdown) >/dev/null 2>&1 || true
  cat "$scratch/$name.log"
  printf 'N3_CASE=%s EXIT=%s\n' "$name" "$code"
  return "$code"
}
normal() { :; }
remove_data() {
  python3 - "$1" <<'PY'
from pathlib import Path
import sys
textcheck=Path('packages/envoy/internal/textcheck/BUILD.bazel')
t=textcheck.read_text()
entries={
    "shared": '        "//packages/envoy:tree",  # keep\n',
    "cmd": '        "//packages/envoy/cmd/dispatch:files_all_any_go_but_all_any_test_go_all_testdata_all",  # keep\n',
    "internal": '        "//packages/envoy/internal/dispatch:tree",  # keep\n',
}
for line in (entries[name] for name in sys.argv[1].split(",")):
    assert t.count(line)==1, line
    t=t.replace(line,'',1)
    print("REMOVED", line.strip())
textcheck.write_text(t)
PY
}
run_case normal normal
grep -q -- '--- PASS: TestNoReaderBypassesTheSettingsTable' "$scratch/normal.log"
grep -q -- '--- PASS: TestARowWithoutItsReadSiteFindsTheRead' "$scratch/normal.log"
grep -q -- '--- PASS: TestTheGuardSeesAReadUnderAnyImportName' "$scratch/normal.log"
for case in cmd-only internal-only; do
  case "$case" in
    cmd-only) entries=cmd ;;
    internal-only) entries=internal ;;
  esac
  run_case "$case" remove_data "$entries"
  grep -q -- '--- PASS: TestNoReaderBypassesTheSettingsTable' "$scratch/$case.log"
  printf 'N3_MASKED_BY_SHARED_TREE=%s passed with only the row-specific entry removed\n' "$case"
done
for case in cmd internal all; do
  case "$case" in
    cmd) entries=shared,cmd; missing='\.\./\.\./cmd/dispatch' ;;
    internal) entries=shared,internal; missing='\.\./dispatch' ;;
    all) entries=shared,cmd,internal; missing='\.\./\.\./cmd/dispatch' ;;
  esac
  if run_case "$case" remove_data "$entries"; then
    printf 'N3_CONTROL_DID_NOT_FAIL=%s\n' "$case"
    exit 1
  fi
  grep -q -- '--- FAIL: TestNoReaderBypassesTheSettingsTable' "$scratch/$case.log"
  grep -Eq "walk $missing: .*no such file or directory" "$scratch/$case.log"
done
printf 'N3_PROOF_COMPLETE=each independently missing root and removal of all suppliers fails the sandboxed checker\n'
