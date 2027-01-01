#!/usr/bin/env bash
# Runs the control (no mutant) and then each mutant patch against the tests it must fail.
set -u
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root/packages/daemon"
W=./internal/workspace
THREE="./internal/shimwire ./internal/shim ./cmd/legion"
R3='^(TestTheRetiredWorkspaceWorkFramesDecodeAsUnknownFrames|TestShimForwardsAnOlderDaemonsWorkspaceReadToItsChild|TestTheLauncherHasNoWorkspaceReadCommand)$'
RSTART='^(TestStartAtBranchRefusesToLeaveWorkOnlyTheWorkingCopyReaches|TestStartAtBranchRefusesAnEditWrittenAfterItsFirstRead|TestStartAtBranchMovesPastAnotherWorkspacesWorkingCopy)$'
RVIRT='^TestAVirtualWorkspaceStartsOnOriginAndItsClonesGitHoldsItsChange$'
RHALF='^TestACheckoutOnAVirtualCloneLeftShallowMakesItWhole$'
RKEPT='^TestAVirtualProvisionKeepsTheCheckoutTheVolumeHolds$'
RREFS='^(TestAVirtualProvisionFollowsARenamedDefaultBranch|TestAVirtualCloneHoldsTheIssuesTaskBranches)$'
RRETRY='^(TestAVirtualRetryStartsNoBranchDeletedBeforeRegistration|TestProvisionRetryAfterOriginDeletesAnUnregisteredBranch|TestAProvisionAfterProvenancePruningKeepsLocalWork)$'
RTASK='^TestATaskCopysLockIsFreeAfterItsReleaseWhileAForkedChildHoldsItsDescriptor$'
RDEL='^TestProvisionRetryAfterOriginDeletesAnUnregisteredBranch$'
RDELV='^(TestProvisionRetryAfterOriginDeletesAnUnregisteredBranch|TestAVirtualRetryStartsNoBranchDeletedBeforeRegistration)$'
RSTARTS='^(TestAVirtualProvisionFollowsARenamedDefaultBranch|TestAVirtualCloneHoldsTheIssuesTaskBranches|TestAVirtualWorkspaceStartsOnOriginAndItsClonesGitHoldsItsChange)$'
RALLW="^(${RSTART:2:-2}|${RVIRT:1:-1}|${RHALF:1:-1}|${RKEPT:1:-1}|${RREFS:2:-2}|${RRETRY:2:-2}|${RTASK:1:-1})\$"

echo "jj: $(command -v jj) $(jj --version 2>&1 | head -n 1); git: $(git --version)"
results=()
run_one() {
  local name=$1 patch=$2 pkgs=$3 re=$4
  if [ -n "$patch" ]; then
    if ! git -C "$root" apply "$root/.mutants/$patch"; then
      echo "MUTANT $name PATCH-FAILED"; results+=("$name:PATCH-FAILED"); return
    fi
    echo "MUTANT $name applied: $(git -C "$root" diff --stat | tail -n 1)"
  fi
  # shellcheck disable=SC2086
  go test -count=1 -timeout 20m -v -run "$re" $pkgs > "/tmp/mut-$name.log" 2>&1
  local rc=$?
  if [ -n "$patch" ]; then
    git -C "$root" apply -R "$root/.mutants/$patch" || echo "MUTANT $name REVERT-FAILED"
  fi
  echo "MUTANT $name RC=$rc tracked-changes-after=$(git -C "$root" status --porcelain --untracked-files=no | wc -l)"
  grep -E '^(--- (PASS|FAIL|SKIP)|    --- (PASS|FAIL|SKIP)|ok |FAIL|panic:|testing: warning)|_test\.go:[0-9]+: ' "/tmp/mut-$name.log" | cut -c1-400 | head -n 120
  echo "END $name"
  results+=("$name:$rc")
}

run_named() {
  case $1 in
    3tests) run_one 3tests m-3tests.patch "$THREE" "$R3" ;;
    start) run_one start m-start.patch "$W" "$RSTART" ;;
    virtual) run_one virtual m-virtual.patch "$W" "$RVIRT" ;;
    virtualstart) run_one virtualstart m-virtualstart.patch "$W" "$RVIRT" ;;
    halfbuilt) run_one halfbuilt m-halfbuilt.patch "$W" "$RHALF" ;;
    kept) run_one kept m-kept.patch "$W" "$RKEPT" ;;
    refs) run_one refs m-refs.patch "$W" "$RREFS" ;;
    retryprune) run_one retryprune m-retryprune.patch "$W" "$RRETRY" ;;
    retryconfig) run_one retryconfig m-retryconfig.patch "$W" "$RRETRY" ;;
    taskcopy) run_one taskcopy m-taskcopy.patch "$W" "$RTASK" ;;
    abandonunproven) run_one abandonunproven m-abandonunproven.patch "$W" "$RDEL" ;;
    abandonheads) run_one abandonheads m-abandonheads.patch "$W" "$RDELV" ;;
    straybookmark) run_one straybookmark m-straybookmark.patch "$W" "$RSTARTS" ;;
    sidehead) run_one sidehead m-sidehead.patch "$W" "$RSTARTS" ;;
    wrongbase) run_one wrongbase m-wrongbase.patch "$W" "$RDEL" ;;
    *) echo "MUTANT $1 UNKNOWN"; results+=("$1:PATCH-FAILED") ;;
  esac
}

# With no arguments: the control and every mutant. With names: the control and those mutants.
names=("$@")
[ ${#names[@]} -eq 0 ] && names=(3tests start virtual virtualstart halfbuilt kept refs retryprune retryconfig taskcopy)
run_one control "" "$THREE $W" "^(${R3:2:-2}|${RALLW:2:-2})\$"
for n in "${names[@]}"; do run_named "$n"; done
echo "SUMMARY ${results[*]}"
ok=1
for r in "${results[@]}"; do
  case $r in
    control:0) ;;
    control:*) ok=0 ;;
    *:0|*:PATCH-FAILED) ok=0 ;;
  esac
done
echo "VERDICT ok=$ok (control passes and every mutant fails)"
[ $ok -eq 1 ]
