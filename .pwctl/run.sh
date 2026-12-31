#!/usr/bin/env bash
# Batched negative controls of #18515, run at the repository root of the tested head: bash .pwctl/run.sh
# Each control's patch is applied, only the tests it must fail are run, and the patch is reverted.
set -u
root=$(pwd)
here=$root/.pwctl
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctl.XXXXXX") || { printf 'PWCTL no scratch directory\n'; exit 2; }
mkdir -p "$out/logs" "$out/drv" "$out/ev" || { printf 'PWCTL cannot make the log directories in %s\n' "$out"; exit 2; }
say() { printf 'PWCTL %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out root=$root head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) cpus=$(nproc)"
[ -n "${LEGION_TEST_PG_DSN:-}" ] || { say "LEGION_TEST_PG_DSN is not set: no control can run"; exit 2; }
command -v python3 >/dev/null || { say "no python3"; exit 2; }
nats=${LEGION_E2E_NATS_BIN:-$(command -v nats-server || true)}
if [ -z "$nats" ]; then
  GOWORK=off GOFLAGS=-mod=readonly go -C packages/envoy build -o "$out/nats-server" github.com/nats-io/nats-server/v2 >"$out/logs/nats-build.log" 2>&1 &&
    nats=$out/nats-server
fi
[ -x "$nats" ] || { say "no nats-server: $(tail -3 "$out/logs/nats-build.log")"; exit 2; }
export LEGION_E2E_NATS_BIN=$nats
say "nats-server $("$nats" --version 2>&1)"

unit() {
  local name=$1 pkgs=$2 re=$3 log=$out/logs/$1-unit.log rc start=$SECONDS
  # shellcheck disable=SC2086 # pkgs is a list of packages
  (cd packages/daemon && go test -count=1 -v -timeout 20m -run "$re" $pkgs) >"$log" 2>&1
  rc=$?
  say "$name unit exit=$rc secs=$((SECONDS - start)) pkgs=[$pkgs]"
  python3 -I "$here/report.py" "$log" "$re"
}

live() {
  local name=$1 drv=$2 part=$3 ev=$out/ev/$1-$3 log=$out/logs/$1-$3.log rc start=$SECONDS
  mkdir -p "$ev"
  LEGION_E2E_DRIVER=$drv PARENT_WAITS_EVIDENCE_DIR=$ev timeout -k 10 600 bash scripts/e2e/parent-waits.sh "$part" >"$log" 2>&1
  rc=$?
  say "$name live $part exit=$rc secs=$((SECONDS - start))"
  python3 -I "$here/report.py" "$log"
  find "$ev" -name nats.log -delete
}

sums() { local f; for f in "$@"; do sha256sum "$f"; done; }

control() {
  local name=$1 patch=$2 pkgs=$3 re=$4 parts=$5 files=() before after part drv
  say "begin $name"
  if [ -n "$patch" ]; then
    patch=$here/patches/$patch.patch
    mapfile -t files < <(git apply --numstat "$patch" | cut -f3)
    if ! git apply --check "$patch" >"$out/logs/$name-apply.log" 2>&1; then
      say "$name NOT-APPLIED: $(head -c 400 "$out/logs/$name-apply.log")"
      return
    fi
    before=$(sums "${files[@]}")
    git apply "$patch" || { say "$name NOT-APPLIED after --check passed"; return; }
    say "$name applied to ${files[*]}"
  fi
  [ -z "$re" ] || unit "$name" "$pkgs" "$re"
  if [ -n "$parts" ]; then
    drv=$out/drv/$name.test
    if (cd packages/daemon && go test -c -tags e2e -o "$drv" ./internal/daemon) >"$out/logs/$name-build.log" 2>&1; then
      for part in $parts; do live "$name" "$drv" "$part"; done
    else
      say "$name DRIVER-BUILD-FAILED: $(tail -5 "$out/logs/$name-build.log" | tr '\n' ' ')"
    fi
    rm -f "$drv"
  fi
  if [ -n "$patch" ]; then
    git apply -R "$patch" || { say "$name REVERT-FAILED; stopping"; exit 3; }
    after=$(sums "${files[@]}")
    [ "$before" = "$after" ] || { say "$name: the files differ after the revert; stopping"; exit 3; }
    say "$name reverted"
  fi
}

all="released-and-closed no-child-input older-wire held-boot stream-orders restart-orders listing-orders"
moved='TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo'
closing='TestAReplacedTaskWorkerOfAMovedChildStartsInTheTreeItsIssueMovedTo|TestATaskStartInATreeWhoseCleanupHasBegunStartsNothing'
daemon_unit='^(TestAChildsTaskLaunchesItsWorkerInTheTreeItsIssueIsPlacedIn|TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo|TestAChildsTaskStartsNothingUntilTheTreeItsIssueIsPlacedInIsRecorded|TestATaskLaunchHeldAtItsLastCheckAnswersWithTheErrorOfWhatHoldsIt|TestTaskLaunchDoesNotSpawnAfterItsIssueStopsDuringConfirmation|TestANativeTaskRecoveryReplacementStartsOnlyForItsOwnRecordedNotice|TestANativeTaskRelaunchesAfterItsRecoveryReplacementIsStoppedBeforeItBinds|TestTheStateNamesTheChildWaitsLiveAdmissionJudges|TestAReplacedTaskWorkerOfAMovedChildStartsInTheTreeItsIssueMovedTo|TestATaskStartInATreeWhoseCleanupHasBegunStartsNothing)$'

control head '' "./internal/admit ./internal/daemon" "$daemon_unit" "$all"
control A-claim-retree A-claim-retree ./internal/daemon "^(TestAChildsTaskLaunchesItsWorkerInTheTreeItsIssueIsPlacedIn|$moved|$closing)\$" ''
control R-retree-early R-retree-early ./internal/daemon "^($closing)\$" ''
control R-no-tree-hold R-no-tree-hold ./internal/daemon "^($closing)\$" ''
control R-bind-check-restored R-bind-check-restored ./internal/daemon "^($moved)\$" ''
control R-no-retire R-no-retire ./internal/daemon "^($moved)\$" ''
control A-placement-absent A-placement-absent ./internal/daemon '^(TestAChildsTaskStartsNothingUntilTheTreeItsIssueIsPlacedInIsRecorded)$' ''
control A-hold-as-release A-hold-as-release ./internal/daemon '^(TestATaskLaunchHeldAtItsLastCheckAnswersWithTheErrorOfWhatHoldsIt|TestTaskLaunchDoesNotSpawnAfterItsIssueStopsDuringConfirmation|TestANativeTaskRecoveryReplacementStartsOnlyForItsOwnRecordedNotice|TestANativeTaskRelaunchesAfterItsRecoveryReplacementIsStoppedBeforeItBinds)$' ''
control A-projection-child-waits A-projection-child-waits ./internal/admit '^(TestTheStateNamesTheChildWaitsLiveAdmissionJudges)$' ''
control j j-row2-swapped-sends '' '' stream-orders
control k k-duplicate-after-success '' '' "released-and-closed no-child-input"
control a a-blanket-wait '' '' "$all"
control b b-undeclared-consumer '' '' released-and-closed
control c c-close-not-refused '' '' released-and-closed
control e e-early-release '' '' released-and-closed
control f f-second-take '' '' released-and-closed
control g g-closed-before-own-tree '' '' released-and-closed
control g2 g2-legacy-reorder '' '' released-and-closed
control g3 g3-legacy-only '' '' released-and-closed
control d d-unbound-todo-reverted '' '' older-wire
control h h-admit-legacy-waits '' '' older-wire
control i i-notice-twice '' '' "released-and-closed listing-orders"
control D-full D-full-readmit '' '' held-boot
control D-seq D-seq-only '' '' held-boot
control D2 D2-equal-sequence-guards '' '' held-boot
control D3 D3-listing-readmits '' '' held-boot
say "done"
