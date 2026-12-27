#!/usr/bin/env bash
# usage: proxy-case.sh <checkout> <binary> <package-dir> <case> <out-dir> <through|bypass|none> <url-pattern> <timeout>
# Runs one compiled test case with HTTP_PROXY naming a proxy that records.
#   through: the case fails, and the proxy's log holds a request that matches <url-pattern>
#   bypass:  the case passes, and the proxy's log is empty
set -Eeuo pipefail
kit=$(cd "$(dirname "$0")" && pwd -P)
src=$1 binary=$2 package=$3 case=$4 out=$5/$4 want=$6 pattern=$7 limit=$8
mkdir -p "$out"
python3 "$kit/recording-proxy.py" "$out/proxy.log" "$out/port" & proxy=$!
trap 'kill "$proxy" 2>/dev/null || :' EXIT
for _ in $(seq 100); do [ -s "$out/port" ] && break; sleep 0.1; done
address=http://127.0.0.1:$(cat "$out/port")
# The proxy answers before the case runs, so an empty log means no request came and not a dead proxy.
[ "$(curl -s -o /dev/null -w '%{http_code}' --noproxy '' -x "$address" http://192.0.2.1/ready)" = 502 ]
grep -qx 'GET http://192.0.2.1/ready' "$out/proxy.log"; : >"$out/proxy.log"
status=0
(cd "$src/$package" && env -u NO_PROXY -u no_proxy -u HTTPS_PROXY -u https_proxy -u ALL_PROXY -u TEST_SRCDIR \
  HTTP_PROXY="$address" http_proxy="$address" TESTCONTAINERS_RYUK_DISABLED=true \
  "$binary" -test.v -test.count=1 -test.timeout="$limit" -test.run="^$case\$") >"$out/test.log" 2>&1 || status=$?
kill -0 "$proxy"
requests=$(wc -l <"$out/proxy.log")
printf '%s want=%s exit=%s proxied_requests=%s\n' "$case" "$want" "$status" "$requests" | tee "$out/result.txt"
sort "$out/proxy.log" | uniq -c | head -n 20
grep -qE "^=== RUN +$case\$" "$out/test.log" || { echo "FAIL $case did not run"; exit 1; }
! grep -qE '^ *--- SKIP:' "$out/test.log" || { echo "FAIL $case skipped"; exit 1; }
case $want in
  through)
    [ "$status" != 0 ] || { echo "FAIL $case passed, and its request should have failed at the proxy"; exit 1; }
    grep -qE "$pattern" "$out/proxy.log" || { echo "FAIL $case failed with no request like $pattern at the proxy"; tail -n 40 "$out/test.log"; exit 1; } ;;
  bypass)
    [ "$status" = 0 ] && grep -qE "^--- PASS: $case " "$out/test.log" || { echo "FAIL $case"; tail -n 60 "$out/test.log"; exit 1; }
    [ "$requests" = 0 ] || { echo "FAIL $case passed, and $requests of its requests went to the proxy"; exit 1; } ;;
  *) echo "FAIL want is through or bypass, not $want"; exit 1 ;;
esac
echo "PASS $case $want"
