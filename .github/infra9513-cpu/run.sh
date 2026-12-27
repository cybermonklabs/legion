#!/usr/bin/env bash
set -uo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
part=${1:?usage: run.sh PART PARTS OUTPUT_DIRECTORY}
parts=${2:?usage: run.sh PART PARTS OUTPUT_DIRECTORY}
out=${3:?usage: run.sh PART PARTS OUTPUT_DIRECTORY}
work=${RUNNER_TEMP:?}/cpu
mkdir -p "$out" "$work"
out=$(realpath "$out")
(cd "$packet" && sha256sum --check SHA256SUMS) || exit $?
export GOTOOLCHAIN=auto
build() {
  local name=$1 commit=$2
  git init --quiet "$work/$name" &&
    git -C "$work/$name" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion "$commit" &&
    git -C "$work/$name" checkout --quiet "$commit" &&
    (cd "$work/$name/packages/envoy" && go test -c -tags natslive -o "$work/$name.test" ./internal/catchup)
}
build ours 91f2a28db780f56ffde73cd2fcf58e8a3107f448 || exit $?
build base 2c5411f029713177b7e5bb76c706f673f4113e1f || exit $?
lscpu > "$out/lscpu.txt"
grep 'Model name' "$out/lscpu.txt"
one() {
  local source=$1 case=$2 round=$3 code=0
  (cd "$work/$source/packages/envoy/internal/catchup" &&
    /usr/bin/time -f 'wall=%e user=%U sys=%S' -o "$out/$source-$round-$case.time" "$work/$source.test" -test.run "^$case\$" -test.v -test.count=1 -test.timeout=120s) > "$out/$source-$round-$case.log" 2>&1 || code=$?
  echo "$code" > "$out/$source-$round-$case.exit"
}
for round in 1 2 3; do
  for source in base ours; do
    one "$source" TestANoticeIsNotSentWhileItsReplicasHubCheckRefuses "$round"
  done
done
n=0
while IFS= read -r case; do
  if ((n % parts == part - 1)); then
    one ours "$case" 1
  fi
  n=$((n + 1))
done < "$packet/cases.txt"
