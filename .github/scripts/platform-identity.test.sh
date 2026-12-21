#!/usr/bin/env bash
# Tests for platform-identity.sh, over this machine's Debian package database: it prints one line
# LEGION_PLATFORM=<64 hex digits>, the same on a second run; with --manifest the digest is the
# sha256 of the files.txt it writes, which holds no file of /etc, packages.txt names libc6 with its
# files, and programs.txt resolves bash and names libpq.so.5, the library python3 loads through
# ctypes, resolved or absent; a program the search path finds that no package owns is hashed by
# its own bytes, so a changed byte of it changes the digest (the control); an include and a library
# search directory of gcc's that no package owns are lines whether missing or empty, a header or a
# library placed there, and a changed byte of the header, change the digest, and a file below the
# library directory, which the linker does not read, does not; a package this machine does not
# have is a line of its own, not the end of the script, which is what the browser image's legs
# need; a dpkg database it cannot read gives no digest, exit 1 and dpkg's own words, whether the
# status file cannot be read, an installed package's files list is lost, or a query of the gcc
# closure fails; and an unknown argument is a usage error.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
. "$here/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
identity() { bash "$here/platform-identity.sh" "$@"; }

echo "case: one line, the same on a second run, over the files its manifest holds"
first=$(identity --manifest "$work/m")
check "one LEGION_PLATFORM line of 64 hex digits" "$(contains "$first" '^LEGION_PLATFORM=[0-9a-f]\{64\}$')"
check "the same on a second run, without a manifest" "$(is "$(identity)" "$first")"
check "the digest is the sha256 of files.txt" "$(is "LEGION_PLATFORM=$(sha256sum < "$work/m/files.txt" | cut -c1-64)" "$first")"
check "packages.txt names libc6 with its files" "$(contains "$(cat "$work/m/packages.txt")" '^libc6\(:[a-z0-9]*\)\? [^ ]* [1-9][0-9]* [0-9a-f]\{64\}$')"
check "programs.txt resolves bash" "$(contains "$(cat "$work/m/programs.txt")" '^bash /')"
check "programs.txt names libpq.so.5, resolved or absent" "$(contains "$(cat "$work/m/programs.txt")" '^\(libpq\.so\.5 /\|absent libpq\.so\.5$\)')"
check "no file of /etc is hashed" "$(is "$(grep -c '  /etc/' "$work/m/files.txt" || true)" 0)"

echo "case: a program no package owns is keyed by its bytes (the control)"
mkdir -p "$work/bin"
printf '#!/bin/sh\necho one\n' > "$work/bin/jq"
chmod +x "$work/bin/jq"
path="$work/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
before=$(LEGION_PLATFORM_PATH=$path identity --manifest "$work/planted")
check "a planted jq changes the digest" "$(is "$([ "$before" != "$first" ] && echo changed)" changed)"
check "and is hashed by its path" "$(contains "$(cat "$work/planted/files.txt")" "  $work/bin/jq\$")"
printf '#!/bin/sh\necho two\n' > "$work/bin/jq"
after=$(LEGION_PLATFORM_PATH=$path identity)
check "a changed byte of it changes the digest again" "$(is "$([ "$after" != "$before" ] && echo changed)" changed)"

echo "case: a file in a search directory of gcc's that no package owns changes the digest"
# A gcc first on the search path that answers as gcc does with one more directory of each kind:
# -E -v searches $work/include ahead of /usr/include, listed when it exists and `ignoring
# nonexistent directory` when it does not; -print-search-dirs names $work/lib among its libraries.
# Every run below uses this gcc, so only those directories tell their digests apart.
mkdir -p "$work/gccbin"
cat > "$work/gccbin/gcc" << PLANTED
#!/bin/sh
if [ "\$1" = -print-search-dirs ]; then
  echo 'install: /usr/lib/gcc/legion-test/13/'
  echo 'programs: =/usr/libexec/gcc/legion-test/13/'
  echo 'libraries: =$work/lib/:'
  exit 0
fi
if [ -d "$work/include" ]; then
  listed=" $work/include"
else
  echo 'ignoring nonexistent directory "$work/include"' >&2
  listed=
fi
echo '#include <...> search starts here:' >&2
if [ -n "\$listed" ]; then echo "\$listed" >&2; fi
echo ' /usr/include' >&2
echo 'End of search list.' >&2
PLANTED
chmod +x "$work/gccbin/gcc"
gccpath="$work/gccbin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
missing=$(LEGION_PLATFORM_PATH=$gccpath identity --manifest "$work/gcc-missing")
check "a missing include directory is a line of files.txt" "$(contains "$(cat "$work/gcc-missing/files.txt")" "^missing-dir  $work/include\$")"
check "and so is a missing library directory" "$(contains "$(cat "$work/gcc-missing/files.txt")" "^missing-library-dir  $work/lib\$")"
mkdir "$work/include" "$work/lib"
empty=$(LEGION_PLATFORM_PATH=$gccpath identity --manifest "$work/gcc-empty")
check "an empty include directory is another line" "$(contains "$(cat "$work/gcc-empty/files.txt")" "^search-dir  $work/include\$")"
check "and an empty library directory" "$(contains "$(cat "$work/gcc-empty/files.txt")" "^library-dir  $work/lib\$")"
check "and another digest" "$(is "$([ "$empty" != "$missing" ] && echo changed)" changed)"
printf '#define LEGION_PLANTED 1\n' > "$work/include/stdio.h"
planted=$(LEGION_PLATFORM_PATH=$gccpath identity --manifest "$work/gcc-planted")
check "a header placed there changes the digest" "$(is "$([ "$planted" != "$empty" ] && echo changed)" changed)"
check "and is hashed by its path" "$(contains "$(cat "$work/gcc-planted/files.txt")" "^[0-9a-f]\{64\}  $work/include/stdio.h\$")"
printf '#define LEGION_PLANTED 2\n' > "$work/include/stdio.h"
changed=$(LEGION_PLATFORM_PATH=$gccpath identity)
check "a changed byte of it changes the digest again" "$(is "$([ "$changed" != "$planted" ] && echo changed)" changed)"
printf 'no package owns this library\n' > "$work/lib/libplanted.so"
library=$(LEGION_PLATFORM_PATH=$gccpath identity --manifest "$work/gcc-library")
check "a library placed in the library directory changes the digest" "$(is "$([ "$library" != "$changed" ] && echo changed)" changed)"
check "and is hashed by its path" "$(contains "$(cat "$work/gcc-library/files.txt")" "^[0-9a-f]\{64\}  $work/lib/libplanted.so\$")"
mkdir "$work/lib/below"
printf 'the linker reads no deeper than the directory\n' > "$work/lib/below/libbelow.so"
below=$(LEGION_PLATFORM_PATH=$gccpath identity)
check "a file below the library directory, which the linker does not read, changes nothing" "$(is "$below" "$library")"

echo "case: a package this machine does not have is a line of its own"
# The browser image holds fewer packages than a host runner: before this case the script ended
# there, under pipefail, with nothing on either stream and no digest for setup-bazel to export.
set +e
absent=$(LEGION_PLATFORM_EXTRA_PACKAGE=legion-no-such-package identity --manifest "$work/absent" 2> "$work/absent.err")
status=$?
set -e
check "it exits 0" "$(is "$status" 0)"
check "and prints a digest" "$(contains "$absent" '^LEGION_PLATFORM=[0-9a-f]\{64\}$')"
check "which is not the digest without it" "$(is "$([ "$absent" != "$first" ] && echo changed)" changed)"
check "the package is a line of files.txt" "$(contains "$(cat "$work/absent/files.txt")" '^absent-package legion-no-such-package$')"
check "packages.txt names it too" "$(contains "$(cat "$work/absent/packages.txt")" '^absent-package:legion-no-such-package ')"
check "and dpkg's own words about it reach nobody" "$(is "$(wc -c < "$work/absent.err" | tr -d ' ')" 0)"

# A digest without the packages dpkg could not read would let two runners that differ in them share
# a key, so each dpkg failure below must end the script with no digest. failed <name> <command...>:
# runs the script so, and checks it exits 1, prints no LEGION_PLATFORM line and leaves its reason
# on stderr.
failed() {
  local name=$1 out status
  shift
  set +e
  out=$("$@" 2> "$work/$name.err")
  status=$?
  set -e
  check "it exits 1" "$(is "$status" 1)"
  check "and prints no digest" "$(is "$out" "")"
  check "and says it gives none" "$(contains "$(cat "$work/$name.err")" 'so this runner gives no LEGION_PLATFORM$')"
}
fake_status='Package: legion-fake\nStatus: install ok installed\nPriority: optional\nSection: misc\nInstalled-Size: 1\nMaintainer: Legion <legion@example.com>\nArchitecture: all\nVersion: 1.0\nDescription: a package of no files list\n\n'

echo "case: a status file dpkg cannot read gives no digest"
# A directory where the status file goes, which dpkg-query cannot read under any uid (a mode-000
# file root still reads): its every query exits 2.
mkdir -p "$work/admin-unreadable/status" "$work/admin-unreadable/info"
DPKG_ADMINDIR=$work/admin-unreadable failed unreadable identity
check "dpkg's own words reach stderr" "$(contains "$(cat "$work/unreadable.err")" "^platform-identity: dpkg-query: error: reading package info file .*status'*: Is a directory")"

echo "case: an installed package whose files list dpkg lost gives no digest"
# dpkg-query -L of it exits 0 and prints no path, only "Package '...' does not contain any files
# (!)": hashed so, the package would hold no file.
mkdir -p "$work/admin-no-list/info"
printf '%b' "$fake_status" > "$work/admin-no-list/status"
DPKG_ADMINDIR=$work/admin-no-list LEGION_PLATFORM_EXTRA_PACKAGE=legion-fake failed no-list identity
check "it names the package" "$(contains "$(cat "$work/no-list.err")" '^platform-identity: dpkg-query -L legion-fake listed no file of an installed package')"

echo "case: a failed query of the gcc closure gives no digest"
# A dpkg-query first on PATH whose -W of gcc-13, a Depends of gcc the closure walks, exits 2 as
# an unreadable database does; every other query is the real one's.
mkdir -p "$work/dpkg-planted"
cat > "$work/dpkg-planted/dpkg-query" << PLANTED
#!/bin/sh
for arg in "\$@"; do last=\$arg; done
if [ "\$1" = -W ] && [ "\$last" = gcc-13 ]; then echo "dpkg-query: error: planted for gcc-13" >&2; exit 2; fi
exec $(command -v dpkg-query) "\$@"
PLANTED
chmod +x "$work/dpkg-planted/dpkg-query"
PATH=$work/dpkg-planted:$PATH failed closure identity
check "it names the query" "$(contains "$(cat "$work/closure.err")" '^platform-identity: dpkg-query -W gcc-13 exited 2')"

echo "case: an unknown argument is a usage error"
set +e
identity --bogus > /dev/null 2>&1
status=$?
set -e
check "exits 2" "$(is "$status" 2)"

summary "platform-identity.sh"
