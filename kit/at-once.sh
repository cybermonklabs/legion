#!/usr/bin/env bash
# usage: at-once.sh <new-checkout> <new-binary> <previous-checkout> <previous-binary> <image> <out-dir> <most-tries>
# Runs TestSmoke against a listener that exits at once, the two heads in turn, until the new head has
# failed 3 times where the container's address was already gone and the previous head has once.
# Every try counts. Exit 0: each try of the new head shows the exit code and the log. 1: one did not. 3: the path was not reached.
set -Eeuo pipefail
new=$1 newbin=$2 previous=$3 previousbin=$4 image=$5 out=$6 most=$7
mkdir -p "$out"; bad=0 reached=0 gap=0 tries=0
try() {
  local started status=0
  started=$(date +%s%3N)
  (cd "$1/packages/envoy/internal/smoke" && env -u HTTP_PROXY -u http_proxy -u TEST_SRCDIR TESTCONTAINERS_RYUK_DISABLED=true ENVOY_SMOKE_IMAGE="$image" \
    "$2" -test.v -test.count=1 -test.timeout=3m -test.run='^TestSmoke$') >"$3" 2>&1 || status=$?
  code=$status took=$(($(date +%s%3N) - started))
}
while [ "$tries" -lt "$most" ] && { [ "$reached" -lt 3 ] || [ "$gap" -lt 1 ]; }; do
  tries=$((tries + 1))
  log=$out/new-$tries.log; try "$new" "$newbin" "$log"; path=no why=
  [ "$code" != 0 ] || why+=' passed'
  grep -qE '^=== RUN +TestSmoke$' "$log" || why+=' did-not-run'
  ! grep -qE '^=== RUN +TestSmoke/' "$log" || why+=' went-on'
  grep -qE '_test\.go:[0-9]+: start listener: ' "$log" || why+=' not-at-the-wait'
  grep -q 'the container is exited, exit code 9' "$log" || why+=' no-exit-code'
  grep -q '^ *the listener stopped at once$' "$log" || why+=' no-log'
  [ "$took" -le 35000 ] || why+=' too-long'
  if grep -qE "start listener: read the container's address: .*has no address" "$log"; then path=yes; reached=$((reached + 1)); fi
  [ -z "$why" ] || bad=$((bad + 1))
  echo "new $tries: exit=$code ms=$took address-gone=$path${why:+ FAIL:$why}" | tee -a "$out/result.txt"
  log=$out/previous-$tries.log; try "$previous" "$previousbin" "$log"; path=no shown=yes
  grep -q '^ *the listener stopped at once$' "$log" || shown=no
  if grep -qE "read the listener container's address: .*has no address" "$log"; then path=yes; [ "$shown" = yes ] || gap=$((gap + 1)); fi
  echo "previous $tries: exit=$code ms=$took address-gone=$path log-shown=$shown" | tee -a "$out/result.txt"
done
echo "tries=$tries new-bad=$bad new-address-gone=$reached previous-gap=$gap" | tee -a "$out/result.txt"
[ "$bad" = 0 ] || { echo FAIL; exit 1; }
[ "$reached" -ge 1 ] && [ "$gap" -ge 1 ] || { echo 'NO RESULT: the path was not reached on both sides'; exit 3; }
echo PASS
