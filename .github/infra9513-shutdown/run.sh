#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY}
work=${RUNNER_TEMP:?}/shutdown
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
source=dd03eb4b58507cfd94eab58f1d405667e3ff23b2
member=747585396082e54cf4efcb2aab3b12dc4916d9e8
git init --quiet "$work/legion"
git -C "$work/legion" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion "$source"
git -C "$work/legion" checkout --quiet "$source"
git -C "$work/legion" apply "$packet/overlay.patch"
git init --quiet "$work/member"
git -C "$work/member" fetch --quiet --depth=1 https://github.com/sjawhar/nats-server "$member"
git -C "$work/member" checkout --quiet "$member"
export GOTOOLCHAIN=auto GOWORK=off
cd "$work/legion/packages/envoy"
cp go.mod "$work/fixed.mod"
cp go.sum "$work/fixed.sum"
go mod edit -replace "github.com/nats-io/nats-server/v2=$work/member" "$work/fixed.mod"
go test -c -tags natslive -o "$work/stock.test" ./internal/catchup
go test -c -tags natslive -modfile="$work/fixed.mod" -o "$work/fixed.test" ./internal/catchup
go version -m "$work/stock.test" | grep -A1 nats-server/v2 > "$out/stock-server.txt"
go version -m "$work/fixed.test" | grep -A1 nats-server/v2 > "$out/fixed-server.txt"
cat "$out/stock-server.txt" "$out/fixed-server.txt"
cd internal/catchup
cases='^(TestAFirstPassUnderARestoredIdentityMeetsEveryHeadAndRestoresItsIndexKeys|TestEveryReaderAnswersTheResolutionCase24e2Rt33)$'
batch() {
  local arm=$1 round=$2 n
  for n in 1 2 3 4 5 6 7 8 9 10; do
    ( code=0; "$work/$arm.test" -test.run "$cases" -test.v -test.count=1 -test.timeout=54s > "$out/$arm-$round-$n.log" 2>&1 || code=$?; echo "$code" > "$out/$arm-$round-$n.exit" ) &
  done
  wait
}
for round in 1 2 3 4 5 6 7 8; do
  if (( round % 2 )); then batch stock "$round"; batch fixed "$round"; else batch fixed "$round"; batch stock "$round"; fi
done
for arm in stock fixed; do
  runs=0 failed=0 stalled=0
  for exit_file in "$out/$arm"-*.exit; do
    runs=$((runs + 1))
    [[ $(cat "$exit_file") == 0 ]] || failed=$((failed + 1))
    if grep -q 'had not shut down' "${exit_file%.exit}.log"; then stalled=$((stalled + 1)); fi
  done
  echo "SHUTDOWN arm=$arm processes=$runs failed=$failed stalled=$stalled" | tee -a "$out/summary.txt"
done
