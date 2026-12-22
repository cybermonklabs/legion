#!/usr/bin/env bash
# The check of //packages/dispatch:import_closure_fixture_test, which bazel/bun/runner.sh runs from
# packages/dispatch in its copy of the test's files. $1 is the runfiles path of
# :import_closure_fixture, the closure of e2e/a-spec.ts on the stub stack, which the runner also
# copied onto the copy's root (--overlay).
#
# expected.txt lists each file that closure holds, with its sha256: the spec, the Playwright config
# with its global setup, the static server, the module the spec imports, and the two files that
# module reads by path, e2e/fixtures/a.json and the build output e2e/fixtures/generated.bin.
# e2e/b-spec.ts, the module only it imports and the file that module reads are not in it.
set -euo pipefail
fixture=e2e/__tests__/fixtures/import-closure

# listing <directory>: "<sha256>  <path>" for each file under the directory, sorted by path.
listing() {
  (cd "$1" && find -L . -type f | sed 's#^\./##' | LC_ALL=C sort | while IFS= read -r file; do
    printf '%s  %s\n' "$(sha256sum < "$file" | cut -c1-64)" "$file"
  done)
}

want=$(grep -v '^#' "$fixture/expected.txt")
status=0
# What the build wrote: these files at their paths from the root, and no other file.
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
