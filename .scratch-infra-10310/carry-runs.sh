#!/usr/bin/env bash
# Scratch only (INFRA-10310, the record carry rule): red at the test commit, green and 14 faults at
# the tip, then the real case of #18561 against legion-v45.4.0, with a control, in one Job.
# The script copies itself out of the tree first, because it checks out other commits.
set -uo pipefail
if [[ -z ${CARRY_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/carry-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/*.sh .scratch-infra-10310/*.patch "$copy/"
  CARRY_RUNS_COPY=$copy exec bash "$copy/carry-runs.sh" "$@"
fi
here=$CARRY_RUNS_COPY
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
red=2cb6c7ca9a262d8c13471046e4f7cf6d9522c52b
tip=d72d616bbde1755a3a6393656d3d47479f0f46e0
pr18561=79457261a11240082e0680aaa1f462b489a6fb0b
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
echo "SCRATCH head=$(git rev-parse HEAD) parent=$(git rev-parse HEAD^) shallow=$(git rev-parse --is-shallow-repository)"
gitc() { git -c user.name=scratch -c user.email=scratch@example.com -c commit.gpgsign=false "$@"; }

cases() {
  python3 -I - "$1" <<'PY'
import sys, xml.etree.ElementTree as ET
path = sys.argv[1]
try:
    root = ET.parse(path).getroot()
except Exception as error:
    print(f"CASES UNKNOWN: {path}: {error}")
    raise SystemExit(0)
cases = list(root.iter("testcase"))
failed = [c.get("name") for c in cases if c.find("failure") is not None or c.find("error") is not None]
print(f"CASES {len(cases)} cases, {len(failed)} failed")
for name in failed:
    print(f"CASE FAILED {name}")
PY
}

testlogs() {
  printf '%s/packages/daemon/cmd/migration-rollback-check/migration-rollback-check_test/test.xml' "$(bazel info bazel-testlogs 2>/dev/null)"
}

phase() {
  local name=$1 commit=$2
  shift 2
  git checkout -q --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD)"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  cases "$(testlogs)"
  eval "status_$name=$status"
}

phase red "$red" "$unit"
phase green "$tip" "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test

fault() {
  local name=$1 patch=$2
  git checkout -q --detach "$tip"
  git apply "$here/$patch" || { echo "PHASE $name: the patch did not apply"; exit 1; }
  echo "PHASE $name applied:"
  git diff -- packages
  echo "PHASE $name begin $(date -u +%FT%TZ)"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$tip" "$unit"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  cases "$(testlogs)"
  git checkout -- packages
  if git diff --quiet -- packages; then
    echo "PHASE $name reset: the tree matches $tip"
  else
    echo "PHASE $name reset: the tree still differs"
    exit 1
  fi
  eval "status_$name=$status"
}

for f in f1own f2rel f3case f4zip f5sub f6kind f7path f8utf16 f9word f10link f11lfs f12parse f13empty f14deep f15fetch; do
  fault "$f" "$f.patch"
done

# The real case: the tip with #18561 at 79457261 merged, against legion-v45.4.0, which that head's record
# does not list (it lists 43.3.0 to 45.2.0).
git checkout -q --detach "$tip"
if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
  git fetch -q --unshallow --no-tags origin || { echo "DEMO: cannot unshallow"; exit 1; }
fi
git fetch -q --no-tags origin "$pr18561" 'refs/tags/legion-v45.4.0:refs/tags/legion-v45.4.0' || { echo "DEMO: cannot fetch"; exit 1; }
release=$(git rev-parse 'refs/tags/legion-v45.4.0^{commit}')
gitc merge -q --no-edit "$pr18561" || { echo "DEMO: #18561 does not merge"; exit 1; }
demo=$(git rev-parse HEAD)
echo "DEMO candidate=$demo (tip $tip + #18561 $pr18561) previous=$release"
bazel build --config=ci //packages/daemon/cmd/migration-rollback-check || { echo "DEMO: build failed"; exit 1; }
binary=$(bazel info --config=ci execution_root 2>/dev/null)/$(bazel cquery --config=ci --output=files //packages/daemon/cmd/migration-rollback-check 2>/dev/null)
copied=$RUNNER_TEMP/migration-rollback-check
cp "$binary" "$copied" || { echo "DEMO: no binary at $binary"; exit 1; }
echo "DEMO binary=$binary sha256=$(sha256sum "$copied" | cut -d' ' -f1)"
echo "DEMO tree of $release: $(git ls-tree -r --full-tree "$release" | wc -l) entries"
echo "DEMO real begin $(date -u +%FT%TZ)"
"$copied" refs/tags/legion-v45.4.0 "$demo"
status_real=$?
echo "DEMO real end $(date -u +%FT%TZ) exit=$status_real"

# The control: a copy of legion-v45.4.0 with one file that names the table, against the same merge.
git checkout -q --detach "$release"
mkdir -p docs
printf 'The actor_owners table is planted here.\n' >docs/carry-control.md
git add docs/carry-control.md
gitc commit -q -m "carry control: name actor_owners"
control=$(git rev-parse HEAD)
git checkout -q --detach "$demo"
gitc merge -q --no-edit "$control" || { echo "DEMO: the control does not merge"; exit 1; }
controlled=$(git rev-parse HEAD)
echo "DEMO control previous=$control candidate=$controlled begin $(date -u +%FT%TZ)"
"$copied" "$control" "$controlled"
status_control=$?
echo "DEMO control end $(date -u +%FT%TZ) exit=$status_control"
git checkout -q --detach "$tip"

echo "VERDICT red=$status_red green=$status_green f1own=$status_f1own f2rel=$status_f2rel f3case=$status_f3case f4zip=$status_f4zip f5sub=$status_f5sub f6kind=$status_f6kind f7path=$status_f7path f8utf16=$status_f8utf16 f9word=$status_f9word f10link=$status_f10link f11lfs=$status_f11lfs f12parse=$status_f12parse f13empty=$status_f13empty f14deep=$status_f14deep f15fetch=$status_f15fetch real=$status_real control=$status_control (want 3 0 3 3 3 3 3 3 3 3 3 3 3 3 3 3 3 0 1)"
[[ $status_red == 3 && $status_green == 0 && $status_f1own == 3 && $status_f2rel == 3 && $status_f3case == 3 && $status_f4zip == 3 && $status_f5sub == 3 &&
  $status_f6kind == 3 && $status_f7path == 3 && $status_f8utf16 == 3 && $status_f9word == 3 && $status_f10link == 3 && $status_f11lfs == 3 &&
  $status_f12parse == 3 && $status_f13empty == 3 && $status_f14deep == 3 && $status_f15fetch == 3 && $status_real == 0 && $status_control == 1 ]]
