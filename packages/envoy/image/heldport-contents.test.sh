#!/usr/bin/env bash
# packages/envoy/image/heldport-contents.test.sh
#
# The held-port image, loaded under HELDPORT_IMAGE, against the listener image it is built on,
# loaded under LISTENER_IMAGE, both listed by image-listing.sh:
#
#   1. the two listings differ in three lines alone: /usr/local/bin/envoy-listener is another
#      program at root's 0755, /usr/local/libexec is a directory of root's 0755, and
#      /usr/local/libexec/envoy-listener is the listener image's /usr/local/bin/envoy-listener,
#      byte for byte, at root's 0755; the configuration, accounts and packages are the listener's;
#   2. the entrypoint is the wrapper: with no PORT it exits 1 naming the socket it would ask;
#   3. the real listener runs from /usr/local/libexec: with no machine ID it refuses to start.
#
# It prints a PASS: or FAIL: line per property and then `heldport-contents.test.sh: passed` or
# `heldport-contents.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/image/heldport-contents.test.sh (HELDPORT_IMAGE and LISTENER_IMAGE set)
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
heldport=${HELDPORT_IMAGE:?the tag the held-port image is loaded under}
listener=${LISTENER_IMAGE:?the tag the listener image is loaded under}
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/heldport-contents.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

passed=0
failed=0
check() { # <property> <true|false> <what was seen>
  if [ "$2" = true ]; then
    passed=$((passed + 1))
    echo "PASS: $1"
  else
    failed=$((failed + 1))
    echo "FAIL: $1 ($3)"
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
holds() { case $1 in *"$2"*) echo true ;; *) echo false ;; esac; }

echo "case 1: the held-port image is the listener image but for its envoy-listener"
for name in heldport listener; do
  status=0
  bash "$here/image-listing.sh" "${!name}" >"$work/$name.listing" 2>"$work/$name.err" || status=$?
  check "image-listing.sh lists the $name image" "$(is "$status" 0)" "exit $status: $(<"$work/$name.err")"
done
field() { # <listing> <path> <field number>: that field of the path's file line
  awk -v path="$2" -v n="$3" '$1 == "file" && $2 == path { print $n }' "$1"
}
listener_binary=$(field "$work/listener.listing" /usr/local/bin/envoy-listener 7)
want=$(grep -v '^file /usr/local/bin/envoy-listener \|^file /usr/local/libexec' "$work/listener.listing")
got=$(grep -v '^file /usr/local/bin/envoy-listener \|^file /usr/local/libexec' "$work/heldport.listing")
check "every other line, the configuration, accounts and packages among them, is the listener image's" \
  "$(is "$got" "$want")" "diff: $(diff <(echo "$want") <(echo "$got") | head -20 | tr '\n' ';')"
check "/usr/local/libexec is a directory of root's 0755" \
  "$(is "$(grep '^file /usr/local/libexec ' "$work/heldport.listing")" "file /usr/local/libexec d 0:0 0755")" \
  "$(grep '^file /usr/local/libexec ' "$work/heldport.listing" || echo none)"
check "/usr/local/libexec/envoy-listener is the listener image's envoy-listener, at root's 0755" \
  "$(is "$(field "$work/heldport.listing" /usr/local/libexec/envoy-listener 4) $(field "$work/heldport.listing" /usr/local/libexec/envoy-listener 5) $(field "$work/heldport.listing" /usr/local/libexec/envoy-listener 7)" "0:0 0755 $listener_binary")" \
  "$(grep '^file /usr/local/libexec/' "$work/heldport.listing" || echo none); the listener's $listener_binary"
wrapper=$(grep '^file /usr/local/bin/envoy-listener ' "$work/heldport.listing" || true)
check "/usr/local/bin/envoy-listener is another program, at root's 0755" \
  "$(is "$(field "$work/heldport.listing" /usr/local/bin/envoy-listener 4) $(field "$work/heldport.listing" /usr/local/bin/envoy-listener 5) $(holds "$wrapper" "$listener_binary")" "0:0 0755 false")" \
  "$wrapper"
check "the held-port image holds no other path under /usr/local/libexec" \
  "$(is "$(grep -c '^file /usr/local/libexec' "$work/heldport.listing")" 2)" "$(grep '^file /usr/local/libexec' "$work/heldport.listing" | tr '\n' ';')"

echo "case 2: the entrypoint is the wrapper"
set +e
out=$(docker run --rm --network none "$heldport" 2>&1)
status=$?
set -e
check "with no PORT it exits 1 naming the abstract socket it would ask" \
  "$(is "$status $(holds "$out" "envoy-listener-heldport: @legion-envoy-held-port-")" "1 true")" "exit $status: $out"

echo "case 3: the real listener runs from /usr/local/libexec"
set +e
out=$(docker run --rm --network none --entrypoint /usr/local/libexec/envoy-listener "$heldport" 2>&1)
status=$?
set -e
check "with no machine ID it refuses to start, exit 1" \
  "$(is "$status $(holds "$out" "ENVOY_MACHINE_ID is required")" "1 true")" "exit $status: $out"

if [ "$failed" -eq 0 ]; then
  echo "heldport-contents.test.sh: passed"
else
  echo "heldport-contents.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
