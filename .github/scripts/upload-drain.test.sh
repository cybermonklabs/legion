#!/usr/bin/env bash
# What remote-cache.sh's pending_uploads still waits for, in each shape of the proxy's log. The
# drain reads this count: a write it does not count is a record the job can end without.
# usage: upload-drain.test.sh [<remote-cache.sh>]
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../../bazel/sh/test-lib.sh"
script=${1:-$(dirname -- "${BASH_SOURCE[0]}")/../actions/setup-bazel/remote-cache.sh}
root=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/upload-drain.XXXXXX")
trap 'rm -rf -- "$root"' EXIT

# The file ends in a dispatch that would run on a source, so take the parser alone: the awk program
# and pending_uploads, up to the line that closes it.
awk '/^# An object key in bazel-remote/ { on = 1 }
  on { print }
  /^pending_uploads\(\)/ { seen = 1 }
  on && seen && /^}$/ { exit }' "$script" > "$root/parser.sh"
grep -q '^pending_uploads()' "$root/parser.sh" || {
  echo "UNKNOWN: $script holds no pending_uploads to test" >&2
  exit 1
}
# shellcheck disable=SC1090,SC1091 # a file this test just wrote out of the script under test
source "$root/parser.sh"

ac=1111111111111111111111111111111111111111111111111111111111111111
cas=2222222222222222222222222222222222222222222222222222222222222222
empty=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
put_ac="2026-12-27T03:00:00Z  PUT 200     1.2ms /ac/$ac"
put_cas="2026-12-27T03:00:00Z  PUT 200     1.2ms /cas/$cas"
put_empty="2026-12-27T03:00:00Z  PUT 200     1.2ms /cas/$empty"
refused="2026-12-27T03:00:00Z  PUT 400     1.2ms /cas/$cas"
grpc_ac="2026-12-27T03:00:00Z GRPC AC PUT $ac OK"
up_ac="2026-12-27T03:00:01Z S3 UPLOAD legion-cache prefix/ac/${ac:0:2}/$ac OK"
up_cas="2026-12-27T03:00:01Z S3 UPLOAD legion-cache prefix/cas.v2/${cas:0:2}/$cas OK"
# A record of this step is a blob and the action cache entry that names it, so both must be waited
# for: the pair is the case the drain exists for.
pair_pending=("$put_cas" "$put_ac" "$up_cas")
pair_done=("${pair_pending[@]}" "$up_ac")
down_ac="2026-12-26T03:00:00Z S3 DOWNLOAD legion-cache prefix/ac/${ac:0:2}/$ac OK"
down_cas="2026-12-26T03:00:00Z S3 DOWNLOAD legion-cache prefix/cas.v2/${cas:0:2}/$cas OK"
dropped='2026-12-27T03:00:01Z too many uploads queued'

pending() { # the count for a log of the lines given
  printf '%s\n' "$@" > "$root/log"
  pending_uploads "$root/log"
}

echo "pending_uploads of $script:"
check 'a write with no upload yet is still pending' "$(is "$(pending "$put_ac")" 1)"
check 'a write and its upload are done' "$(is "$(pending "$put_ac" "$up_ac")" 0)"
check 'an upload the proxy logged before the write line is done' "$(is "$(pending "$up_ac" "$put_ac")" 0)"
check "a write bazel-remote refused is not a write" "$(is "$(pending "$refused")" 0)"
check 'the empty blob is never uploaded' "$(is "$(pending "$put_empty")" 0)"
check 'a gRPC write counts as the HTTP one does' "$(is "$(pending "$grpc_ac")" 1)"
check 'an upload the proxy dropped is not counted against the job' "$(is "$(pending "$put_cas" "$dropped")" 0)"
check 'a content blob read from the bucket needs no upload of its own' \
  "$(is "$(pending "$down_cas" "$put_cas")" 0)"
# The step this drain exists for reads a pass record and writes that key again for every test whose
# key did not change, so a read must not stand for the write that follows it.
check 'an action cache key read, then written again, is pending' "$(is "$(pending "$down_ac" "$put_ac")" 1)"
check 'an action cache key read, written, then uploaded, is done' \
  "$(is "$(pending "$down_ac" "$put_ac" "$up_ac")" 0)"
check 'a log with no write at all is done' "$(is "$(pending '2026-12-27T03:00:00Z GET 200 /status')" 0)"
check "a record's blob uploaded but not its action cache entry is pending" \
  "$(is "$(pending "${pair_pending[@]}")" 1)"
check "a record whose blob and entry both went up is done" "$(is "$(pending "${pair_done[@]}")" 0)"

summary "the upload drain counts the writes a job must wait for"
