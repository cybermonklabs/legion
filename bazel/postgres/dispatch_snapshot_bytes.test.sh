#!/usr/bin/env bash
# dispatch_snapshot_bytes.test.sh ARCHIVE pg_snapshot.sh LAUNCHER POSTGRES LOCALE_CTYPE CLOCK BUILDER TAR [BUILDER_INPUT ...]
# Bazel's cache can give ARCHIVE from another machine and another day; the second build is this machine's.
set -euo pipefail

archive=$1 tar=$8
again=$TEST_TMPDIR/again.tar.zst
# A machine with other locales than the one that built ARCHIVE.
mkdir "$TEST_TMPDIR/bin"
printf '#!/bin/sh\necho POSIX\n' >"$TEST_TMPDIR/bin/locale"
chmod +x "$TEST_TMPDIR/bin/locale"
env -u TEST_UNDECLARED_OUTPUTS_DIR PATH="$TEST_TMPDIR/bin:$PATH" bash "${@:2:7}" "$again" "${@:9}"
sha256sum "$archive" "$again"
cmp -s "$archive" "$again" && exit

echo "dispatch_snapshot_bytes: two builds from the same inputs differ, in the files below or in the archive's own fields:" >&2
for side in archive again; do
  mkdir "$TEST_TMPDIR/$side"
  "$tar" -xf "${!side}" --no-same-owner -C "$TEST_TMPDIR/$side"
done
diff -rq "$TEST_TMPDIR/archive" "$TEST_TMPDIR/again" >&2 || true
exit 1
