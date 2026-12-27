#!/usr/bin/env bash
set -uo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
part=${1:?usage: run.sh PART PARTS OUTPUT_DIRECTORY}
parts=${2:?usage: run.sh PART PARTS OUTPUT_DIRECTORY}
out=${3:?usage: run.sh PART PARTS OUTPUT_DIRECTORY}
work=${RUNNER_TEMP:?}/cpu
mkdir -p "$out" "$work/bin"
out=$(realpath "$out")
(cd "$packet" && sha256sum --check SHA256SUMS) || exit $?
export GOTOOLCHAIN=auto
git init --quiet "$work/ours" &&
  git -C "$work/ours" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion 91f2a28db780f56ffde73cd2fcf58e8a3107f448 &&
  git -C "$work/ours" checkout --quiet 91f2a28db780f56ffde73cd2fcf58e8a3107f448 || exit $?
cd "$work/ours/packages/envoy" || exit $?
go test -c -tags natslive -o "$work/ours.test" ./internal/catchup &&
  go build -o "$work/bin/plain" ./cmd/catchup &&
  go build -tags natslive -o "$work/bin/natslive" ./cmd/catchup || exit $?
export TESTCONTAINERS_RYUK_DISABLED=true TEST_SRCDIR=$work/bin
export ENVOY_TEST_BINARIES='{"command":"envoy-catchup","binaries":[{"flags":[],"path":"plain"},{"flags":["-tags","natslive"],"path":"natslive"}]}'
lscpu > "$out/lscpu.txt"
grep 'Model name' "$out/lscpu.txt"
cd internal/catchup || exit $?
busy() { awk '/^cpu /{print $2 + $3 + $4 + $7 + $8 + $9}' /proc/stat; }
hz=$(getconf CLK_TCK)
sleep 10
before=$(busy)
sleep 20
echo "idle_cores=$(awk -v a="$before" -v b="$(busy)" -v h="$hz" 'BEGIN{printf "%.3f", (b - a) / h / 20}')" | tee "$out/idle.txt"
n=0
while IFS= read -r case; do
  if ((n % parts == part - 1)); then
    for round in 1 2; do
      code=0
      before=$(busy)
      /usr/bin/time -f 'wall=%e user=%U sys=%S' -o "$out/ours-$round-$case.time" "$work/ours.test" -test.run "^$case\$" -test.v -test.count=1 -test.timeout=120s > "$out/ours-$round-$case.log" 2>&1 || code=$?
      awk -v a="$before" -v b="$(busy)" -v h="$hz" 'BEGIN{printf "machine_cpu=%.2f\n", (b - a) / h}' >> "$out/ours-$round-$case.time"
      echo "$code" > "$out/ours-$round-$case.exit"
    done
  fi
  n=$((n + 1))
done < "$packet/cases.txt"
