#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY}
work=${RUNNER_TEMP:?}/renew
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
lscpu > "$out/lscpu.txt"
export GOTOOLCHAIN=auto GOWORK=off TESTCONTAINERS_RYUK_DISABLED=true
for arm in head noreorder; do
  commit=$(cat "$packet/$arm.commit")
  git init --quiet "$work/$arm"
  git -C "$work/$arm" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion "$commit"
  git -C "$work/$arm" checkout --quiet "$commit"
  (cd "$work/$arm/packages/envoy" && go test -c -tags natslive -o "$work/$arm.test" ./internal/catchup)
  go version -m "$work/$arm.test" | grep -A1 nats-server/v2 > "$out/$arm-server.txt"
  printf '%s %s\n' "$arm" "$commit" >> "$out/identity.txt"
done
cat "$out"/*-server.txt "$out/identity.txt"
renewal='^TestARenewalDecidesTheHeldSendAgainPart1Of2$'
sighting='^TestAKeyNamingAnotherSessionIsARefusedCase$'
batch() {
  local arm=$1 round=$2 n
  for n in 1 2 3 4 5 6 7 8 9 10; do
    (
      cd "$work/$arm/packages/envoy/internal/catchup"
      code=0 case_name=$renewal
      if (( n > 7 )); then case_name=$sighting; fi
      "$work/$arm.test" -test.run "$case_name" -test.v -test.count=1 -test.timeout=54s > "$out/$arm-$round-$n.log" 2>&1 || code=$?
      echo "$code" > "$out/$arm-$round-$n.exit"
    ) &
  done
  wait
}
for round in $(seq 1 16); do
  if (( round % 2 )); then batch head "$round"; batch noreorder "$round"; else batch noreorder "$round"; batch head "$round"; fi
done
for arm in head noreorder; do
  for kind in renewal sighting; do
    runs=0 failed=0
    for exit_file in "$out/$arm"-*.exit; do
      n=${exit_file%.exit} n=${n##*-}
      if [[ $kind == renewal ]]; then (( n <= 7 )) || continue; else (( n > 7 )) || continue; fi
      runs=$((runs + 1))
      [[ $(cat "$exit_file") == 0 ]] || failed=$((failed + 1))
    done
    echo "RENEW arm=$arm case=$kind runs=$runs failed=$failed" | tee -a "$out/summary.txt"
  done
done
