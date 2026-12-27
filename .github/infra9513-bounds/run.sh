#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY SECONDS}
seconds=${2:?usage: run.sh OUTPUT_DIRECTORY SECONDS}
work=${RUNNER_TEMP:?}/pair
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
lscpu > "$out/lscpu.txt"
export GOTOOLCHAIN=auto GOWORK=off TESTCONTAINERS_RYUK_DISABLED=true
for arm in candidate repaired; do
  commit=$(cat "$packet/$arm.commit")
  git init --quiet "$work/$arm"
  git -C "$work/$arm" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion "$commit"
  git -C "$work/$arm" checkout --quiet "$commit"
  (cd "$work/$arm/packages/envoy" && go test -c -tags natslive -o "$work/$arm.test" ./internal/catchup)
  printf '%s %s\n' "$arm" "$commit" >> "$out/identity.txt"
done
end=$((SECONDS + seconds))
worker() {
  local name=$1 cases=$2 id=$3 n=0 arm code log=$work/$1-$3.log
  while (( SECONDS < end )); do
    n=$((n + 1))
    for arm in candidate repaired; do
      code=0
      (cd "$work/$arm/packages/envoy/internal/catchup" && "$work/$arm.test" -test.run "$cases" -test.v -test.count=1 -test.timeout=54s) > "$log" 2>&1 || code=$?
      printf '%s %s %s\n' "$name" "$arm" "$code" >> "$out/$name-$id.results"
      if (( code != 0 || n <= 2 )); then cp "$log" "$out/$name-$arm-$id-$n-exit$code.log"; fi
    done
  done
}
worker bound '^TestAReadThatReachesItsBoundEndsAndSaysSo$' 1 &
worker zero '^TestAReaderWhosePendingStaysZeroAnswersBoundEnded$' 1 &
worker nomatch '^TestAReaderWithNoMatchingCopyEndsAtAnUnrelatedTailWithoutAFrame$' 1 &
worker merged '^TestAMergedOrStoredReadOfAnUnlandedHeadAnswersUnavailable$' 1 &
worker paths '^TestEachLandingWaitCountsUnderThePathThatWaits$' 1 &
worker ownrecord '^TestCollectionWaitsForItsOwnRecordBeforeDeletingTheHead$' 1 &
worker heldretire '^TestARetirementWhoseRecordIsHeldAnswersNoSuccessBeforeItLands$' 1 &
worker naked '^TestAnOwnerRetirementRequestWhoseRecordCannotLandIsNakedUntilItLands$' 1 &
worker lookup '^TestDispatchsLookupThatCannotPlaceAHeadAnswersUnavailableAndWritesNothing$' 1 &
worker audit '^TestDispatchsRemovalRetryLogsACommitWhoseFirstTryDidNotSeeItLand$' 1 &
wait
cat "$out"/*.results | awk '{k=$1 " " $2; runs[k]++; if ($3 != 0) failed[k]++} END {for (k in runs) print "PAIR " k " runs=" runs[k] " failed=" failed[k]+0}' | sort | tee "$out/summary.txt"
