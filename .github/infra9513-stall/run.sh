#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY}
work=${RUNNER_TEMP:?}/stall
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
lscpu > "$out/lscpu.txt"
export GOTOOLCHAIN=auto GOWORK=off TESTCONTAINERS_RYUK_DISABLED=true
for arm in without-exception with-13739; do
  commit=$(cat "$packet/$arm.commit")
  git init --quiet "$work/$arm"
  git -C "$work/$arm" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion "$commit"
  git -C "$work/$arm" checkout --quiet "$commit"
  (cd "$work/$arm/packages/envoy" && go test -c -tags natslive -o "$work/$arm.test" ./internal/catchup)
  go version -m "$work/$arm.test" | grep -A1 nats-server/v2 > "$out/$arm-server.txt"
  printf '%s %s\n' "$arm" "$commit" >> "$out/identity.txt"
done
cat "$out"/*-server.txt "$out/identity.txt"
case_name='^TestAFirstPassUnderARestoredIdentityMeetsEveryHeadAndRestoresItsIndexKeys$'
batch() {
  local arm=$1 round=$2 n
  for n in 1 2 3 4 5 6 7 8 9 10; do
    (
      cd "$work/$arm/packages/envoy/internal/catchup"
      code=0
      "$work/$arm.test" -test.run "$case_name" -test.v -test.count=1 -test.timeout=54s > "$out/$arm-$round-$n.log" 2>&1 || code=$?
      echo "$code" > "$out/$arm-$round-$n.exit"
    ) &
  done
  wait
}
for round in $(seq 1 16); do
  if (( round % 2 )); then batch without-exception "$round"; batch with-13739 "$round"; else batch with-13739 "$round"; batch without-exception "$round"; fi
done
for arm in without-exception with-13739; do
  runs=0 failed=0 slow=0 longest=0
  for exit_file in "$out/$arm"-*.exit; do
    log=${exit_file%.exit}.log
    runs=$((runs + 1))
    [[ $(cat "$exit_file") == 0 ]] || failed=$((failed + 1))
    if grep -q '^STOPSLOW ' "$log"; then slow=$((slow + 1)); fi
    ms=$(sed -n 's/^STOPDONE .* ms=//p' "$log" | sort -n | tail -1)
    if (( ${ms:-0} > longest )); then longest=$ms; fi
  done
  echo "STALL arm=$arm runs=$runs failed=$failed stops_over_4s=$slow longest_finished_stop_ms=$longest" | tee -a "$out/summary.txt"
done
