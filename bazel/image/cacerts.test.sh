#!/usr/bin/env bash
# Holds the bundle rules_distroless's cacerts writes at /etc/ssl/certs/ca-certificates.crt from each
# Debian release's ca-certificates (bazel/image/BUILD.bazel) to the bundle that release's own
# update-ca-certificates writes when apt installs the same package on the release's base image,
# committed as bazel/image/testdata/ca-certificates-<release>.crt. On a difference it names the
# release and the first line where the two part.
#
# Usage: cacerts.test.sh <release>=<bundle>:<expected>..., paths from the harness's root.
set -uo pipefail

failures=0
for pair in "$@"; do
  release=${pair%%=*}
  files=${pair#*=}
  bundle=${files%%:*} expected=${files#*:}
  if cmp -s "$bundle" "$expected"; then
    echo "ok: $release: the bundle is the one update-ca-certificates writes ($(grep -c 'BEGIN CERTIFICATE' "$bundle") certificates)"
  else
    echo "FAIL: $release: the bundle differs from $expected:"
    diff "$expected" "$bundle" | head -n 5
    failures=$((failures + 1))
  fi
done
[ "$failures" = 0 ] || { echo "cacerts.test.sh: $failures release(s) differ"; exit 1; }
echo "cacerts.test.sh: every release's bundle is its update-ca-certificates'"
