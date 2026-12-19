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
#
# --host, over the host fixtures of each runner (testdata/host-ids, whose README names each file's
# command), read through stand-ins of uname, getconf, id and sudo and a stand-in root for /proc/sys
# (LEGION_PLATFORM_PROC_SYS): it prints LEGION_ID_KERNEL, LEGION_ID_USER and LEGION_ID_NAMESPACES
# and nothing else; a change of one value read moves its own line alone; equal real and effective
# IDs give another LEGION_ID_USER than the same numbers swapped, and so does a real and an
# effective ID swapped; the order of the groups changes nothing; a missing AppArmor setting is the
# value absent; a read that fails prints no line and exits 1; and on this machine it prints the
# three lines, the same on a second run.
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

# host_values <case> <runner>: a copy of the runner's host fixtures in $work/host/<case>/values,
# which the case then edits: a file each command's output, as testdata/host-ids holds them.
host_values() {
  rm -rf "$work/host/$1"
  mkdir -p "$work/host/$1"
  cp -R "$here/testdata/host-ids/$2" "$work/host/$1/values"
}
# value <case> <file> <text>: the case's file holds the text; drop <case> <file>: it holds no such file.
value() { printf '%s\n' "$3" > "$work/host/$1/values/$2"; }
drop() { rm -f "$work/host/$1/values/$2"; }
# The stand-ins, each printing what its command printed on the runner (HOST_VALUES), and failing
# as a command that cannot read does where the case holds fail-<command>.
mkdir -p "$work/host-standins"
cat > "$work/host-standins/uname" << 'SH'
#!/usr/bin/env bash
[ ! -e "$HOST_VALUES/fail-uname" ] || { echo "uname: cannot get system name" >&2; exit 1; }
read -r release machine < "$HOST_VALUES/uname.txt"
case "$*" in
  -r) echo "$release" ;;
  -m) echo "$machine" ;;
  "-r -m") echo "$release $machine" ;;
  *) echo "stand-in uname: unexpected arguments: $*" >&2; exit 97 ;;
esac
SH
cat > "$work/host-standins/getconf" << 'SH'
#!/usr/bin/env bash
[ ! -e "$HOST_VALUES/fail-getconf" ] || { echo "getconf: Invalid argument" >&2; exit 1; }
[ "$*" = CLK_TCK ] || { echo "stand-in getconf: unexpected arguments: $*" >&2; exit 97; }
echo "$(< "$HOST_VALUES/clk-tck.txt")"
SH
cat > "$work/host-standins/id" << 'SH'
#!/usr/bin/env bash
[ ! -e "$HOST_VALUES/fail-id" ] || { echo "id: cannot find name for user ID" >&2; exit 1; }
case "$*" in
  -ru | -u | -rg | -g | -G) echo "$(< "$HOST_VALUES/id$1.txt")" ;;
  *) echo "stand-in id: unexpected arguments: $*" >&2; exit 97 ;;
esac
SH
cat > "$work/host-standins/sudo" << 'SH'
#!/usr/bin/env bash
[ "$*" = "-n true" ] || { echo "stand-in sudo: unexpected arguments: $*" >&2; exit 97; }
exit "$(< "$HOST_VALUES/sudo-n-true.status")"
SH
chmod +x "$work/host-standins"/*
# run_host <case>: platform-identity.sh --host over the case's values: nothing on PATH but the
# stand-ins and the plain tools the script runs, sudo only where the case holds its status, and a
# stand-in /proc/sys holding each kernel setting whose file the case holds (pid-max.unreadable
# makes kernel.pid_max a directory, which no read of a setting reads). Its output is
# $work/host/<case>/out, its stderr err and its exit status status.
run_host() {
  local dir=$work/host/$1 tool status=0
  rm -rf "$dir/proc" "$dir/bin"
  mkdir -p "$dir/proc/kernel/yama" "$dir/bin"
  if [ -e "$dir/values/pid-max.unreadable" ]; then
    mkdir "$dir/proc/kernel/pid_max"
  elif [ -e "$dir/values/pid-max.txt" ]; then
    cp "$dir/values/pid-max.txt" "$dir/proc/kernel/pid_max"
  fi
  [ ! -e "$dir/values/ptrace-scope.txt" ] || cp "$dir/values/ptrace-scope.txt" "$dir/proc/kernel/yama/ptrace_scope"
  [ ! -e "$dir/values/apparmor-userns.txt" ] ||
    cp "$dir/values/apparmor-userns.txt" "$dir/proc/kernel/apparmor_restrict_unprivileged_userns"
  for tool in bash cat cut sha256sum sort; do
    ln -s "$(type -P "$tool")" "$dir/bin/$tool"
  done
  for tool in uname getconf id; do
    ln -s "$work/host-standins/$tool" "$dir/bin/$tool"
  done
  [ ! -e "$dir/values/sudo-n-true.status" ] || ln -s "$work/host-standins/sudo" "$dir/bin/sudo"
  env -i PATH="$dir/bin" HOST_VALUES="$dir/values" LEGION_PLATFORM_PROC_SYS="$dir/proc" \
    "$dir/bin/bash" "$here/platform-identity.sh" --host > "$dir/out" 2> "$dir/err" || status=$?
  echo "$status" > "$dir/status"
}
# host_line <case> <name>: the case's line of that name, LEGION_ID_<name>=<digest>.
host_line() { grep "^LEGION_ID_$2=" "$work/host/$1/out" || true; }
# same_lines <case> <other case> <name>...: true when each named line of the two runs is one line.
same_lines() {
  local name
  for name in "${@:3}"; do
    [ -n "$(host_line "$1" "$name")" ] && [ "$(host_line "$1" "$name")" = "$(host_line "$2" "$name")" ] || { echo false; return; }
  done
  echo true
}
# moved <case> <other case> <name>: true when the named line of each run is there and they differ.
moved() {
  [ -n "$(host_line "$1" "$3")" ] && [ -n "$(host_line "$2" "$3")" ] && [ "$(host_line "$1" "$3")" != "$(host_line "$2" "$3")" ] &&
    echo true || echo false
}

# Each row: the file a value is read from, the value the case gives it, and the line it is in. A
# uname row gives the release or the machine, the other word of uname.txt staying as it was.
host_rows='uname-release 9.9.9-stand-in KERNEL
uname-machine riscv64 KERNEL
clk-tck.txt 250 KERNEL
pid-max.txt 32768 KERNEL
ptrace-scope.txt 2 KERNEL
id-ru.txt 4242 USER
id-u.txt 4243 USER
id-rg.txt 4244 USER
id-g.txt 4245 USER
id-G.txt 4246 USER
sudo-n-true.status 1 NAMESPACES
apparmor-userns.txt 2 NAMESPACES'
for runner in amd64 arm64 browser; do
  echo "case: --host over the $runner runner's values"
  host_values "$runner" "$runner"
  run_host "$runner"
  check "$runner: exits 0" "$(is "$(< "$work/host/$runner/status")" 0)"
  check "$runner: prints LEGION_ID_KERNEL, LEGION_ID_USER and LEGION_ID_NAMESPACES, each of 64 hex digits, and nothing else" \
    "$(is "$(sed 's/=[0-9a-f]\{64\}$/=<digest>/' "$work/host/$runner/out")" \
      "$(printf 'LEGION_ID_%s=<digest>\n' KERNEL USER NAMESPACES)")"
  while read -r -u 3 file new line; do
    host_values row "$runner"
    read -r release machine < "$work/host/row/values/uname.txt"
    case $file in
      uname-release) value row uname.txt "$new $machine" ;;
      uname-machine) value row uname.txt "$release $new" ;;
      *) value row "$file" "$new" ;;
    esac
    run_host row
    check "$runner: $file $new exits 0" "$(is "$(< "$work/host/row/status")" 0)"
    check "$runner: $file $new moves LEGION_ID_$line" "$(moved row "$runner" "$line")"
    # shellcheck disable=SC2046 # the two other names, one word each
    check "$runner: and no other line" \
      "$(same_lines row "$runner" $(printf '%s\n' KERNEL USER NAMESPACES | grep -vx "$line"))"
  done 3<<< "$host_rows"
done

echo "case: --host keeps real and effective IDs, and uids and gids, apart"
host_values equal amd64
value equal id-ru.txt 1001
value equal id-u.txt 1001
value equal id-rg.txt 118
value equal id-g.txt 118
run_host equal
host_values swapped amd64
value swapped id-ru.txt 118
value swapped id-u.txt 118
value swapped id-rg.txt 1001
value swapped id-g.txt 1001
run_host swapped
check "equal real and effective IDs give another LEGION_ID_USER than the same numbers swapped" "$(moved equal swapped USER)"
host_values real amd64
value real id-ru.txt 1001
value real id-u.txt 0
run_host real
host_values effective amd64
value effective id-ru.txt 0
value effective id-u.txt 1001
run_host effective
check "a real and an effective uid swapped give another LEGION_ID_USER" "$(moved real effective USER)"

echo "case: --host reads the groups in any order alike"
host_values ordered amd64
value ordered id-G.txt "4 100 118 999"
run_host ordered
host_values reordered amd64
value reordered id-G.txt "999 118 100 4"
run_host reordered
check "the groups in another order give the same three lines" \
  "$(is "$( [ -s "$work/host/ordered/out" ] && cat "$work/host/ordered/out")" "$(cat "$work/host/reordered/out")")"

echo "case: --host reads a missing AppArmor setting as absent"
host_values no-apparmor amd64
drop no-apparmor apparmor-userns.txt
run_host no-apparmor
host_values absent-apparmor amd64
value absent-apparmor apparmor-userns.txt absent
run_host absent-apparmor
check "it exits 0" "$(is "$(< "$work/host/no-apparmor/status")" 0)"
check "it moves LEGION_ID_NAMESPACES" "$(moved no-apparmor amd64 NAMESPACES)"
check "to the line of the value absent" "$(same_lines no-apparmor absent-apparmor NAMESPACES)"
check "and no other line" "$(same_lines no-apparmor amd64 KERNEL USER)"

# failed_host <case> <what>: the case's run exits 1 and prints no line, with the reason on stderr.
failed_host() {
  run_host "$1"
  check "$2: exits 1" "$(is "$(< "$work/host/$1/status")" 1)"
  check "$2: prints no line" "$(is "$(wc -c < "$work/host/$1/out" | tr -d ' ')" 0)"
  check "$2: says why on stderr" "$(is "$( [ -s "$work/host/$1/err" ] && echo said)" said)"
}
echo "case: --host prints no line where a read fails"
for tool in uname getconf id; do
  host_values "fail-$tool" amd64
  value "fail-$tool" "fail-$tool" ""
  failed_host "fail-$tool" "a failed $tool"
done
host_values unreadable amd64
value unreadable pid-max.unreadable ""
failed_host unreadable "a kernel.pid_max that cannot be read"

echo "case: --host on this machine"
set +e
host=$(identity --host 2> "$work/host.err")
status=$?
set -e
check "it exits 0" "$(is "$status" 0)"
check "it prints the three lines and nothing else" \
  "$(is "$(sed 's/=[0-9a-f]\{64\}$/=<digest>/' <<< "$host")" "$(printf 'LEGION_ID_%s=<digest>\n' KERNEL USER NAMESPACES)")"
check "the same on a second run" "$(is "$(identity --host 2> /dev/null)" "$host")"

summary "platform-identity.sh"
