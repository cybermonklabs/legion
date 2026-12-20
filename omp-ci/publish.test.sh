#!/usr/bin/env bash
# Runs `publish.sh check-kind` on four copies of stub run 50642331839's saved release.json, one for each setting of its
# draft and prerelease flags. Each kind passes its own copy alone and refuses the other three with the kind message, so
# the copy as saved, a draft with no prerelease flag, is refused for every kind.
#
#   bash omp-ci/publish.test.sh
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
failures=0

fail() {
  echo "FAIL: $*"
  failures=$((failures + 1))
}

# expect <kind> <copy> pass|refuse
expect() {
  local kind=$1 copy=$2 want=$3 out status
  out=$("$here/publish.sh" check-kind "$here/publish.test.$copy.json" "$kind" 2>&1)
  status=$?
  if [ "$want" = pass ] && [ "$status" -eq 0 ]; then
    echo "ok: $kind passes the $copy copy"
  elif [ "$want" = refuse ] && [ "$status" -ne 0 ] && grep -qF "and the kind $kind has" <<<"$out"; then
    echo "ok: $kind refuses the $copy copy: $out"
  else
    fail "$kind on the $copy copy should $want; it exited $status: $out"
  fi
}

[ "$(jq -c '[.draft, .prerelease]' "$here/publish.test.as-saved.json")" = '[true,false]' ] ||
  fail "publish.test.as-saved.json is not the saved stub draft, a draft with no prerelease flag"
for kind in final prerelease stub-draft; do
  for copy in final prerelease stub-draft as-saved; do
    if [ "$copy" = "$kind" ]; then expect "$kind" "$copy" pass; else expect "$kind" "$copy" refuse; fi
  done
done
echo "publish.test.sh: $failures failure(s)"
[ "$failures" -eq 0 ]
