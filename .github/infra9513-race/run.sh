#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY SECONDS}
seconds=${2:?usage: run.sh OUTPUT_DIRECTORY SECONDS}
work=${RUNNER_TEMP:?}/race
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
lscpu > "$out/lscpu.txt"
export GOTOOLCHAIN=auto GOWORK=off TESTCONTAINERS_RYUK_DISABLED=true
commit=$(cat "$packet/source.commit")
git init --quiet "$work/legion"
git -C "$work/legion" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion "$commit"
git -C "$work/legion" checkout --quiet "$commit"
cd "$work/legion/packages/envoy"
go test -c -tags natslive -o "$work/catchup.test" ./internal/catchup
go version -m "$work/catchup.test" | grep -A1 nats-server/v2 > "$out/server.txt"
printf '%s\n' "$commit" > "$out/identity.txt"
cd internal/catchup
end=$((SECONDS + seconds))
worker() {
  local name=$1 cases=$2 id=$3 n=0 failed=0 log=$work/$1-$3.log
  while (( SECONDS < end )); do
    n=$((n + 1))
    if "$work/catchup.test" -test.run "$cases" -test.v -test.count=1 -test.timeout=54s > "$log" 2>&1; then
      (( n > 2 )) || cp "$log" "$out/$name-$id-$n-pass.log"
    else
      failed=$((failed + 1))
      cp "$log" "$out/$name-$id-$n-fail.log"
    fi
  done
  printf '%s %s runs=%d failed=%d\n' "$name" "$id" "$n" "$failed" > "$out/$name-$id.count"
}
for id in 1 2 3 4; do worker texts '^TestTextsLookupKeepsRecentRecordsAcrossTheBucketClockSkew$' "$id" & done
for id in 1 2 3; do worker latestop '^TestALateStopOfServingKeepsTheConsumptionsTheNextServingTook$' "$id" & done
for id in 1 2 3; do worker fallback '^TestEveryConditionalWriteTakesEachRefusalShapeOnTheFallbackSync$/^fallback-sync$/^10071-at-0$' "$id" & done
wait
for name in texts latestop fallback; do
  cat "$out/$name"-*.count | awk -v name="$name" '{split($3,r,"=");split($4,f,"=");runs+=r[2];failed+=f[2]} END {print "RACE case=" name " runs=" runs " failed=" failed}' | tee -a "$out/summary.txt"
done
