#!/usr/bin/env bash
# packages/envoy/image/listing-compare.test.sh
#
# Tests listing-compare.sh over a captured listing and image listings made here, with a stand-in
# `docker` first on PATH that answers `run ... dpkg-query <image> -L <package>` from the image's
# dpkg database as this harness writes it (DOCKER_LISTS/<package>.list) and records each call. No
# image runs. The cases:
#
#   1. a relock's image: curl and ca-certificates moved to other versions; curl's files differ in
#      their hashes (one by its merged /usr path, one its dpkg info file), curl gained a file, the
#      bundle written from ca-certificates differs, and the revision label names a commit: it
#      exits 0, naming each difference, and asks dpkg-query of the two moved packages alone;
#   2. a file of no package differs beside that move, and 3. a file of a package that kept its
#      version differs: it exits 1 naming that file;
#   4. the bundle differs while ca-certificates kept its version: it exits 1 naming it;
#   5. the image lacks a file of the moved package, and 6. the image holds a package the capture
#      lacks: it exits 1 naming it;
#   7. a named file differs, and a named line allows nothing: it exits 0, printing the NOTE;
#   8. three arguments: it exits 2 with its usage.
#
# It prints a PASS: or FAIL: line per property and then `listing-compare.test.sh: passed` or
# `listing-compare.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/image/listing-compare.test.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
script="$root/packages/envoy/image/listing-compare.sh"
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/listing-compare-test.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

image=legion-built/packages/envoy/image:listener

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

mkdir -p "$work/bin" "$work/lists"
cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$DOCKER_LOG"
[ "$1 $2 $3 $4 $5 $6 $7 $8" = "run --rm --network none --entrypoint dpkg-query $DOCKER_IMAGE -L" ] || exit 125
cat "$DOCKER_LISTS/$9.list" 2>/dev/null || { echo "dpkg-query: package '$9' is not installed" >&2; exit 1; }
EOF
chmod +x "$work/bin/docker"
printf '%s\n' /usr/bin/curl /lib/x86_64-linux-gnu/libcurl.so.4 /usr/lib/x86_64-linux-gnu/libcurl-new.so /usr/share/doc/curl/copyright >"$work/lists/curl:amd64.list"
printf '%s\n' /usr/share/ca-certificates/mozilla/A.crt /usr/sbin/update-ca-certificates >"$work/lists/ca-certificates:all.list"
printf '%s\n' /usr/lib/x86_64-linux-gnu/libz.so.1 >"$work/lists/zlib1g:amd64.list"

f() { printf 'file %s f 0:0 %s %s sha256:%s\n' "$1" "${3:-0644}" "${#2}" "$(printf '%s' "$2" | sha256sum | cut -d' ' -f1)"; }
config() { # <revision>
  printf '%s\n' 'config Entrypoint ["envoy-listener"]' \
    "config Labels {\"org.opencontainers.image.revision\":\"$1\",\"org.opencontainers.image.source\":\"https://github.com/cybermonklabs/legion\"}"
}
# captured: the Dockerfile image's listing.
{
  config c224943130dc68b8344121d48be152e3147714c3
  f /etc/motd "welcome"
  f /etc/ssl/certs/ca-certificates.crt "bundle-2025"
  f /usr/bin/curl "curl-7.88.1-15" 0755
  f /usr/lib/x86_64-linux-gnu/libcurl.so.4 "libcurl-7.88.1-15"
  f /usr/lib/x86_64-linux-gnu/libz.so.1 "zlib-1.2.13"
  f /usr/share/ca-certificates/mozilla/A.crt "cert-a-2025"
  f /usr/share/doc/curl/copyright "curl copyright"
  f /var/lib/dpkg/info/curl.md5sums "sums-15"
  echo 'passwd envoy:x:999:999::/home/envoy:/bin/sh'
  echo 'package ca-certificates:all 20250419~deb12u2 installed'
  echo 'package curl:amd64 7.88.1-10+deb12u15 installed'
  echo 'package zlib1g:amd64 1:1.2.13.dfsg-1 installed'
} >"$work/captured.listing"

# relocked [<edit>...]: the relock's image listing, with each edit (a sed expression) applied.
relocked() {
  {
    config ""
    f /etc/motd "welcome"
    f /etc/ssl/certs/ca-certificates.crt "bundle-2026"
    f /usr/bin/curl "curl-7.88.1-16" 0755
    f /usr/lib/x86_64-linux-gnu/libcurl-new.so "added in -16"
    f /usr/lib/x86_64-linux-gnu/libcurl.so.4 "libcurl-7.88.1-16"
    f /usr/lib/x86_64-linux-gnu/libz.so.1 "zlib-1.2.13"
    f /usr/share/ca-certificates/mozilla/A.crt "cert-a-2026"
    f /usr/share/doc/curl/copyright "curl copyright"
    f /var/lib/dpkg/info/curl.md5sums "sums-16"
    echo 'passwd envoy:x:999:999::/home/envoy:/bin/sh'
    echo 'package ca-certificates:all 20250419~deb12u3 installed'
    echo 'package curl:amd64 7.88.1-10+deb12u16 installed'
    echo 'package zlib1g:amd64 1:1.2.13.dfsg-1 installed'
  } | sed "${@:-s/^//}"
}

printf '%s\n' '# the case list' \
  'version *:* the lock moves a package to another build of itself' \
  'derived /etc/ssl/certs/ca-certificates.crt ca-certificates:all cacerts writes the bundle from ca-certificates' >"$work/named.txt"

# run <case> <image listing> [<named file>]: the script, with the stand-in docker.
run() {
  rm -f "$work/$1.log"
  set +e
  env PATH="$work/bin:$PATH" DOCKER_LOG="$work/$1.log" DOCKER_IMAGE="$image" DOCKER_LISTS="$work/lists" \
    bash "$script" "$work/captured.listing" "$2" "${3:-$work/named.txt}" "$image" >"$work/$1.out" 2>"$work/$1.err"
  status=$?
  set -e
  out=$(<"$work/$1.out")
  err=$(<"$work/$1.err")
  calls=$(cat "$work/$1.log" 2>/dev/null || true)
}

echo "case 1: a relock moved curl and ca-certificates"
relocked >"$work/relock.listing"
run relock "$work/relock.listing"
check "exits 0" "$(is "$status" 0)" "exit $status, stdout $out, stderr $err"
check "names no difference as unnamed" "$(is "$(grep -c '^UNNAMED:' <<<"$out" || true)" 0)" "stdout $out"
for line in \
  "NAMED: package curl:amd64: the captured curl:amd64 7.88.1-10+deb12u15 installed, the image's curl:amd64 7.88.1-10+deb12u16 installed -- the lock moves" \
  "NAMED: file /usr/bin/curl: " \
  "NAMED: file /usr/lib/x86_64-linux-gnu/libcurl.so.4: " \
  "NAMED: file /usr/lib/x86_64-linux-gnu/libcurl-new.so: the captured (none)" \
  "NAMED: file /var/lib/dpkg/info/curl.md5sums: " \
  "NAMED: file /usr/share/ca-certificates/mozilla/A.crt: " \
  "NAMED: file /etc/ssl/certs/ca-certificates.crt: the captured /etc/ssl/certs/ca-certificates.crt f 0:0 0644 11 sha256:"; do
  check "prints: $line" "$(holds "$out" "$line")" "stdout $out"
done
check "names curl's files as a moved package's" "$(holds "$out" "a file of curl:amd64, which moved to another version")" "stdout $out"
check "names the bundle by its derived line" "$(holds "$out" "-- cacerts writes the bundle from ca-certificates")" "stdout $out"
check "reads no revision label value as a difference" "$(is "$(holds "$out" "config Labels")" false)" "stdout $out"
check "asks dpkg-query of the two moved packages alone" \
  "$(is "$(sed 's/.* -L //' <<<"$calls" | sort | tr '\n' ' ')" "ca-certificates:all curl:amd64 ")" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 2: a file of no package differs beside the move"
relocked 's/^\(file \/etc\/motd .*\) \([0-9]*\) sha256:.*/\1 8 sha256:00/' >"$work/motd.listing"
run motd "$work/motd.listing"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names /etc/motd unnamed" "$(holds "$out" "UNNAMED: file /etc/motd:")" "stdout $out"
check "still names curl's files" "$(holds "$out" "NAMED: file /usr/bin/curl: ")" "stdout $out"

echo "case 3: a file of a package that kept its version differs"
relocked 's/^\(file \/usr\/lib\/x86_64-linux-gnu\/libz.so.1 .*\) sha256:.*/\1 sha256:00/' >"$work/zlib.listing"
run zlib "$work/zlib.listing"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names libz.so.1 unnamed" "$(holds "$out" "UNNAMED: file /usr/lib/x86_64-linux-gnu/libz.so.1:")" "stdout $out"
check "asks no dpkg-query of zlib1g" "$(is "$(holds "$calls" zlib1g)" false)" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 4: the bundle differs while ca-certificates kept its version"
relocked -e 's/^package ca-certificates:all .*/package ca-certificates:all 20250419~deb12u2 installed/' \
  -e 's/^\(file \/usr\/share\/ca-certificates\/mozilla\/A.crt\) .*/\1 f 0:0 0644 11 sha256:'"$(printf cert-a-2025 | sha256sum | cut -d' ' -f1)"'/' >"$work/bundle.listing"
run bundle "$work/bundle.listing"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the bundle unnamed" "$(holds "$out" "UNNAMED: file /etc/ssl/certs/ca-certificates.crt:")" "stdout $out"

echo "case 5: the image lacks a file of the moved package"
relocked '/^file \/usr\/share\/doc\/curl\/copyright /d' >"$work/removed.listing"
run removed "$work/removed.listing"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the file the image lacks unnamed" \
  "$(holds "$out" "UNNAMED: file /usr/share/doc/curl/copyright: the captured /usr/share/doc/curl/copyright f 0:0 0644 14 sha256:")" "stdout $out"

echo "case 6: the image holds a package the capture lacks"
relocked '$a package libnew1:amd64 1.0-1 installed' >"$work/added.listing"
run added "$work/added.listing"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the package unnamed" "$(holds "$out" "UNNAMED: package libnew1:amd64: the captured (none)")" "stdout $out"

echo "case 7: a named file differs, and a named line allows nothing"
cp "$work/named.txt" "$work/named-motd.txt"
printf '%s\n' 'file /etc/motd the image greets otherwise' 'group nothing* no group differs' >>"$work/named-motd.txt"
run named "$work/motd.listing" "$work/named-motd.txt"
check "exits 0" "$(is "$status" 0)" "exit $status, stdout $out"
check "names /etc/motd with its line's reason" "$(holds "$out" "NAMED: file /etc/motd: ")" "stdout $out"
check "prints a NOTE of the line that allowed nothing" "$(holds "$out" "NOTE: $work/named-motd.txt names group nothing*, which allowed no difference")" "stdout $out"

echo "case 8: three arguments"
set +e
err=$(bash "$script" a b c 2>&1)
status=$?
set -e
check "exits 2 with its usage" "$(is "$status $(holds "$err" "usage: listing-compare.sh")" "2 true")" "exit $status: $err"

if [ "$failed" -eq 0 ]; then
  echo "listing-compare.test.sh: passed"
else
  echo "listing-compare.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
