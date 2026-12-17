#!/usr/bin/env bash
set -euo pipefail
fixture=e2e/__tests__/fixtures/import-closure

listing() {
  (cd "$1" && find -L . -type f | sed 's#^\./##' | LC_ALL=C sort | while IFS= read -r file; do
    printf '%s  %s\n' "$(sha256sum < "$file" | cut -c1-64)" "$file"
  done)
}

want=$(grep -v '^#' "$fixture/expected.txt")
status=0
if ! diff -u <(sed "s#  #  packages/dispatch/$fixture/#" <<< "$want") <(listing "$TEST_SRCDIR/$1"); then
  echo "check-closure.sh: $1 is not the closure expected.txt lists" >&2
  status=1
fi
# What the runner copied: the fixture's e2e/ is no data of this test, so each file the copy holds
# there came from the overlay.
if ! diff -u <(printf '%s\n' "$want") <(listing "$fixture/e2e" | sed 's#  #  e2e/#'); then
  echo "check-closure.sh: the copy's $fixture/e2e is not the closure expected.txt lists" >&2
  status=1
fi
exit "$status"
