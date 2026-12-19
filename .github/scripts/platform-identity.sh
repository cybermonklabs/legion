#!/usr/bin/env bash
# platform-identity.sh [--manifest DIR | --host]: prints LEGION_PLATFORM=<sha256>, the digest of the bytes of
# the runner's own programs a cacheable test runs undeclared (bazel/rc/ci-test-env.bazelrc's test:ci
# PATH reaches them in the system directories): each program of PROGRAMS below, every file of the
# Debian package that installs it and of the packages its shared libraries come from (glibc's among
# them), the packages of EXTRA_PACKAGES, which hold what those programs read besides their libraries
# (python3's standard library and yaml module, perl's modules, file's magic database, terminfo,
# locale data), each library of LOADED_LIBRARIES a program loads at run time with its package and
# libraries (libpq, which python3 loads through ctypes), the installed Depends closure of
# CLOSURE_PACKAGES: the C toolchain go's cgo runs (gcc's cc1, as, ld, crt files, libgcc and the C
# library's headers), and gcc's include search directories with every file under them no package
# here holds. setup-bazel exports it and bazel/rc/ci-test-env.bazelrc's test:ci puts it in every
# test's key. The digest is over one `<sha256>  <path>` line for each regular file, one
# `link:<target>  <path>` line for each symbolic link and one `search-dir  <dir>` or
# `missing-dir  <dir>` line for each search directory, sorted, so the same packages at the same
# versions give the same digest on every runner of a CPU.
#
# A program a cacheable test may run only as a declared tool, or not at all, is not here:
# undeclared-tools.txt refuses it (tar and patch, which differ between runner images, are declared
# tools; tmux no cacheable test runs). Left out of each package: /etc, the configuration an image
# sets, which differs between images whose programs are the same; and the documentation, manual
# pages and message translations, since a test runs in the C locale. A program this runner does
# not have is a line `absent <name>`, a package it does not have is a line
# `absent-package <name>` (the browser image holds fewer packages than a host runner), and a file
# no package owns (the compiled locale archive) is hashed by its path.
#
# With --manifest DIR it also writes DIR/files.txt (the hashed lines), DIR/packages.txt (each
# package, its version, its file count and the digest of its files) and DIR/programs.txt (each
# program and the file it resolves to), the evidence a comparison of two runners reads.
#
# Exits 2 for a usage error, and 1, printing no digest, when dpkg-query is missing or cannot read
# the dpkg database: an exit of 2 or more from it (1 means only that a package or path is unknown),
# or an installed package it lists no file of; and when gcc cannot list its search directories.
# Its own words reach stderr.
#
# With --host it prints, in place of LEGION_PLATFORM, the host's state that a test may read and no
# program's bytes show, three lines, each the SHA-256 of its sorted `<name>=<value>` lines, as
# LEGION_PLATFORM is a digest of sorted lines:
#   LEGION_ID_KERNEL      the kernel's release and machine (uname -r, -m), CLK_TCK (getconf), and
#                         kernel.pid_max and kernel.yama.ptrace_scope;
#   LEGION_ID_USER        the real and effective uid and gid (id -ru, -u, -rg, -g) and the groups
#                         (id -G), sorted numerically;
#   LEGION_ID_NAMESPACES  the exit status of `sudo -n true`, and
#                         kernel.apparmor_restrict_unprivileged_userns.
# A setting this kernel does not have, or a command this machine lacks (sudo in the browser
# container), is the value `absent`; any other read that fails exits 1 with no line printed. They are
# measured in the account that runs this script, which setup-bazel runs as the tests run, in its
# last step, after its sandbox step sets the AppArmor setting the tests then see. setup-bazel writes
# each to the job's environment and to no rc file: a test reads one only through its own
# env_inherit. Its harness names a stand-in root for /proc/sys in LEGION_PLATFORM_PROC_SYS.
set -euo pipefail
export LC_ALL=C

manifest=
host=false
case "${1:-}" in
  --manifest) manifest=${2:?usage: platform-identity.sh [--manifest DIR | --host]}; mkdir -p "$manifest" ;;
  --host) host=true ;;
  "") ;;
  *) echo "usage: platform-identity.sh [--manifest DIR | --host]" >&2; exit 2 ;;
esac

if [ "$host" = true ]; then
  proc=${LEGION_PLATFORM_PROC_SYS:-/proc/sys}
  # setting <path>: REPLY is the value of the kernel setting at <proc>/<path>, absent where this
  # kernel has none.
  setting() {
    REPLY=absent
    [ -e "$proc/$1" ] || return 0
    REPLY=$(cat -- "$proc/$1") || { echo "platform-identity: cannot read $proc/$1" >&2; exit 1; }
  }
  # output <command>...: REPLY is what the command prints.
  output() {
    REPLY=$("$@") || { echo "platform-identity: $* failed" >&2; exit 1; }
  }
  # digest <line>...: the SHA-256 of the lines, sorted.
  digest() { printf '%s\n' "$@" | sort | sha256sum | cut -c1-64; }
  output uname -r
  release=$REPLY
  output uname -m
  machine=$REPLY
  output getconf CLK_TCK
  clk_tck=$REPLY
  setting kernel/pid_max
  pid_max=$REPLY
  setting kernel/yama/ptrace_scope
  ptrace_scope=$REPLY
  output id -ru
  real_uid=$REPLY
  output id -u
  effective_uid=$REPLY
  output id -rg
  real_gid=$REPLY
  output id -g
  effective_gid=$REPLY
  output id -G
  read -ra listed <<< "$REPLY"
  groups=$(printf '%s\n' "${listed[@]}" | sort -n -u)
  sudo_status=absent
  if command -v sudo > /dev/null; then
    sudo_status=0
    sudo -n true > /dev/null 2>&1 < /dev/null || sudo_status=$?
  fi
  setting kernel/apparmor_restrict_unprivileged_userns
  apparmor=$REPLY
  kernel=$(digest "release=$release" "machine=$machine" "CLK_TCK=$clk_tck" "kernel.pid_max=$pid_max" \
    "kernel.yama.ptrace_scope=$ptrace_scope")
  user=$(digest "real_uid=$real_uid" "effective_uid=$effective_uid" "real_gid=$real_gid" \
    "effective_gid=$effective_gid" "groups=${groups//$'\n'/ }")
  namespaces=$(digest "sudo -n true=$sudo_status" "kernel.apparmor_restrict_unprivileged_userns=$apparmor")
  printf 'LEGION_ID_KERNEL=%s\nLEGION_ID_USER=%s\nLEGION_ID_NAMESPACES=%s\n' "$kernel" "$user" "$namespaces"
  exit 0
fi

# The programs the whole-runner hash this replaces covered (the census of what a cacheable test
# runs, and every program #9639's PATH-shim observation saw run), with fish, which clitest's
# completion check runs where it finds it, and without each name a declared tool answers to
# (undeclared-tools.txt refuses those). bunx, codegraph and Pulumi's language plugins install off
# the system directories, so on every runner they are lines `absent <name>`, until one is not.
PROGRAMS=(
  ar as awk base64 basename bash blkid bunx busybox bwrap cat cc chmod cksum cmp codegraph comm cp
  curl cut dash pulumi-language-go pulumi-language-yaml
  date dd df diff dirname docker du echo env false file find fish flock gcc getconf getent getopt
  git grep groups gzip head iconv id install ip jq kill ld ldd ln locale ls lsb_release lscpu mkdir
  mkfifo mkfs.ext4 mktemp mount mv nice nm nohup nproc od openssl paste perl pgrep pkg-config pkill printenv
  ps python python3 readelf readlink realpath rm rmdir sed seq setpriv setsid sh sha256sum shasum
  sleep sort split ssh ssh-keygen stat stdbuf strace sudo systemd-run tac tail taskset tee test
  timeout touch tput tr tree true umount uname uniq unshare unzip wc weed wget whoami xargs yes zsh
)
# libpq5 holds the libpq python3 loads through ctypes (LOADED_LIBRARIES below), named here too so
# that a runner without it is the line `absent-package libpq5`.
EXTRA_PACKAGES=(
  libpython3.12-stdlib libpython3.12-minimal python3-yaml perl-modules-5.38 libmagic-mgc
  ncurses-base ncurses-term locales libc-bin libpq5
)
# Its harness names one more package in LEGION_PLATFORM_EXTRA_PACKAGE, one a runner does not have,
# to show that such a package is a line of its own rather than the end of this script.
[ -n "${LEGION_PLATFORM_EXTRA_PACKAGE:-}" ] && EXTRA_PACKAGES+=("$LEGION_PLATFORM_EXTRA_PACKAGE")
CLOSURE_PACKAGES=(gcc libc6-dev)
# The libraries a program here loads at run time rather than links, which ldd of the program does
# not name: python3 loads libpq through ctypes (scripts/e2e/lib/loopback-dsn.py, which
# //scripts/e2e/lib:bun_test's loopback-dsn.test.ts runs with the host's libpq). Each is found as
# the loader finds it, in ldconfig's cache, and hashed with its package and the libraries it links,
# as a program is; one this runner does not have is a line `absent <name>`.
LOADED_LIBRARIES=(libpq.so.5)
# The directories a cacheable test's PATH holds after its refusals (.bazelrc). Its harness names
# others in LEGION_PLATFORM_PATH, to show a changed program changes the digest.
SYSTEM_PATH=${LEGION_PLATFORM_PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}

command -v dpkg-query > /dev/null || { echo "platform-identity: no dpkg-query on this machine" >&2; exit 1; }

# dpkg_failed <query> <why>: the dpkg database cannot be read, so there is no digest: a digest
# without the packages it could not read would let two runners that differ in them share a key.
# Called in a command substitution, its exit ends that subshell, and set -e then the script. It
# prints dpkg's own words but its notes of a path or package it does not know, which are no error.
dpkg_failed() {
  { grep -v -e 'no path found matching pattern' -e 'no packages found matching' "$work/dpkg-error" || true; } |
    sed 's/^/platform-identity: /' >&2
  echo "platform-identity: dpkg-query $1 $2, so this runner gives no LEGION_PLATFORM" >&2
  exit 1
}

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# Each program's file, and the shared libraries the dynamic loader resolves for it here.
: > "$work/programs"
: > "$work/absent"
: > "$work/candidates"
for name in "${PROGRAMS[@]}"; do
  if ! path=$(PATH=$SYSTEM_PATH type -P "$name" 2> /dev/null) || [ -z "$path" ]; then
    echo "absent $name" >> "$work/programs"
    continue
  fi
  resolved=$(realpath "$path")
  echo "$name $resolved" >> "$work/programs"
  echo "$resolved" >> "$work/candidates"
  { ldd "$resolved" 2> /dev/null || true; } |
    sed -n 's/.*=> \(\/[^ ]*\) .*/\1/p; s/^[[:space:]]*\(\/[^ ]*\) (0x.*/\1/p' |
    xargs -r realpath >> "$work/candidates"
done
# Each loaded library's file, and the shared libraries the dynamic loader resolves for it here.
for name in "${LOADED_LIBRARIES[@]}"; do
  path=$({ PATH=$SYSTEM_PATH ldconfig -p 2> /dev/null || true; } | awk -v n="$name" '$1 == n {print $NF; exit}')
  if [ -z "$path" ] || [ ! -e "$path" ]; then
    echo "absent $name" >> "$work/programs"
    continue
  fi
  resolved=$(realpath "$path")
  echo "$name $resolved" >> "$work/programs"
  echo "$resolved" >> "$work/candidates"
  { ldd "$resolved" 2> /dev/null || true; } |
    sed -n 's/.*=> \(\/[^ ]*\) .*/\1/p; s/^[[:space:]]*\(\/[^ ]*\) (0x.*/\1/p' |
    xargs -r realpath >> "$work/candidates"
done
sort -u "$work/candidates" -o "$work/candidates"

# The package of each candidate, in one dpkg lookup. dpkg records a file under the spelling its
# package shipped, so a path /usr-merge links (/bin, /lib) is asked under both spellings.
while read -r file; do
  printf '%s\n' "$file"
  case $file in /usr/*) printf '%s\n' "${file#/usr}" ;; *) printf '/usr%s\n' "$file" ;; esac
done < "$work/candidates" > "$work/asked"
# dpkg-query -S exits 1 when a path is no package's, as an alternate spelling often is, and 2 when
# it cannot read the database: each call of it here reports 255 for that, which ends xargs (124).
# shellcheck disable=SC2016 # the script's $@ and $status are its own, expanded by its sh.
if ! xargs -d '\n' sh -c 'dpkg-query -S "$@"; status=$?; [ "$status" -le 1 ] || exit 255' sh \
  < "$work/asked" > "$work/owners" 2> "$work/dpkg-error"; then
  dpkg_failed "-S" "exited 2 or more"
fi
# A line is `<package>[:<arch>][, <package>...]: <path>`; the path holds no ": ".
sed -n 's/^\(.*\): \(\/.*\)$/\1 \2/p' "$work/owners" | sed 's/, [^ ]*//g' > "$work/owned"
: > "$work/packages"
: > "$work/unowned"
while read -r file; do
  alternate=$(case $file in /usr/*) printf '%s' "${file#/usr}" ;; *) printf '/usr%s' "$file" ;; esac)
  package=$(awk -v a="$file" -v b="$alternate" '$2 == a || $2 == b {print $1; exit}' "$work/owned")
  if [ -n "$package" ]; then
    echo "${package%%,*}" >> "$work/packages"
  else
    echo "$file" >> "$work/unowned"
  fi
done < "$work/candidates"
# installed <package>: its name as dpkg-query -S spells it (`libc6:amd64`, `bash`) when it is
# installed; nothing for a package that is not, or a virtual name, whose dpkg-query exits 1; and the
# end of the script for an exit of 2 or more (dpkg_failed).
installed() {
  local out status=0
  out=$(dpkg-query -W -f='${Status}\t${binary:Package}\n' "$1" 2> "$work/dpkg-error") || status=$?
  [ "$status" -le 1 ] || dpkg_failed "-W $1" "exited $status"
  awk -F '\t' '$1 == "install ok installed" {print $2; exit}' <<< "$out"
}
# A package of EXTRA_PACKAGES a runner does not have is a line of its own, as an absent program
# is: the browser image holds no libmagic-mgc and no ncurses-term, and a digest must say which.
for package in "${EXTRA_PACKAGES[@]}"; do
  found=$(installed "$package")
  if [ -n "$found" ]; then
    echo "$found" >> "$work/packages"
  else
    echo "absent-package $package" >> "$work/absent"
  fi
done
# The installed Depends and Pre-Depends closure of CLOSURE_PACKAGES. Of each `a | b` group, the
# first alternative installed; a version or architecture qualifier is dropped from a name.
queue=("${CLOSURE_PACKAGES[@]}")
declare -A visited=()
while [ "${#queue[@]}" -gt 0 ]; do
  name=${queue[0]}
  queue=("${queue[@]:1}")
  package=$(installed "$name")
  if [ -z "$package" ] || [ -n "${visited[$package]:-}" ]; then continue; fi
  visited[$package]=1
  echo "$package" >> "$work/packages"
  depends=$(dpkg-query -W -f='${Depends},${Pre-Depends}' "$package" 2> "$work/dpkg-error") ||
    dpkg_failed "-W $package" "exited $? for an installed package"
  while IFS= read -r group; do
    for alternative in ${group//|/ }; do
      [ -n "$alternative" ] || continue
      alternative=${alternative%%:*}
      found=$(installed "$alternative")
      if [ -n "$found" ]; then
        queue+=("$alternative")
        break
      fi
    done
  done < <(printf '%s\n' "$depends" | tr ',' '\n' | sed 's/([^)]*)//g')
done
if [ -e /usr/lib/locale/locale-archive ]; then echo /usr/lib/locale/locale-archive >> "$work/unowned"; fi
sort -u "$work/packages" -o "$work/packages"
sort -u "$work/unowned" -o "$work/unowned"

# Every regular file of each package but its documentation, each hashed once, the hashing spread
# over the runner's CPUs; then each package's digest over its own files' lines.
: > "$work/owned-files"
while read -r package; do
  listed=$(dpkg-query -L "$package" 2> "$work/dpkg-error" < /dev/null) ||
    dpkg_failed "-L $package" "exited $? for an installed package"
  # An installed package lists one path at least (`/.`). With its files list lost, dpkg-query exits
  # 0, warns, and prints "Package '...' does not contain any files (!)": no path, and the package
  # would be hashed as holding no file.
  paths=$(grep '^/' <<< "$listed" || true)
  [ -n "$paths" ] || dpkg_failed "-L $package" "listed no file of an installed package"
  { grep -v -E '^(/etc/|/usr/share/(doc|man|info|lintian|bug|locale)/)' <<< "$paths" || true; } |
    awk -v p="$package" '{print p "\t" $0}' >> "$work/owned-files"
done < "$work/packages"
# A symbolic link is a line `link:<target>  <path>`: gcc is a link to gcc-13, and a moved link
# changes what runs.
: > "$work/links"
cut -f2 "$work/owned-files" | sort -u | while read -r file; do
  if [ -L "$file" ]; then
    printf 'link:%s  %s\n' "$(readlink "$file")" "$file" >> "$work/links"
  elif [ -f "$file" ]; then
    printf '%s\n' "$file"
  fi
done > "$work/regular"
{
  xargs -d '\n' -r -P "$(nproc)" -n 256 sha256sum < "$work/regular"
  cat "$work/links"
} | sort -u -k2 > "$work/files"
: > "$work/package-digests"
while read -r package; do
  awk -F '\t' -v p="$package" '
    NR == FNR { if ($1 == p) want[$2] = 1; next }
    { at = index($0, "  "); if (substr($0, at + 2) in want) print }
  ' "$work/owned-files" "$work/files" > "$work/package-sums"
  version=$(dpkg-query -W -f='${Version}' "$package" 2> /dev/null || echo unknown)
  printf '%s %s %s %s\n' "$package" "$version" "$(wc -l < "$work/package-sums" | tr -d ' ')" \
    "$(sha256sum < "$work/package-sums" | cut -c1-64)" >> "$work/package-digests"
done < "$work/packages"
while read -r file; do
  sha256sum "$file" >> "$work/files"
  printf 'unowned:%s - 1 %s\n' "$file" "$(sha256sum < "$file" | cut -c1-64)" >> "$work/package-digests"
done < "$work/unowned"
# gcc's include search directories, as its preprocessor lists them for C (`gcc -E -v -x c
# /dev/null`), and those it lists as nonexistent, which it searches once they exist: a header in
# one changes what cgo compiles, and gcc searches /usr/local/include, which no package owns, ahead
# of /usr/include. Each is a line `search-dir  <dir>`, or `missing-dir  <dir>` where it does not
# exist, so an empty directory and a missing one differ. Each file or link under one that no line
# above already hashes is hashed by its path as an unowned file is: a header no package owns, in a
# directory no package owns or in one a package does, and a header of a package outside this
# digest's.
: > "$work/search-dirs"
if gcc=$(PATH=$SYSTEM_PATH type -P gcc 2> /dev/null) && [ -n "$gcc" ]; then
  status=0
  verbose=$("$gcc" -E -v -x c /dev/null 2>&1 > /dev/null) || status=$?
  if [ "$status" -ne 0 ]; then
    echo "platform-identity: $gcc -E -v -x c /dev/null exited $status, so its search directories are unknown: $verbose" >&2
    exit 1
  fi
  sed -n 's/^ignoring nonexistent directory "\(.*\)"$/\1/p; /^#include .* search starts here:$/,/^End of search list\.$/s/^ \(\/.*\)$/\1/p' <<< "$verbose" |
    xargs -d '\n' -r realpath -m | sort -u > "$work/search-dirs"
fi
# gcc's library search directories, the `libraries:` line of `gcc -print-search-dirs`, missing ones
# among them: a library or startup file the linker finds in one changes what cgo links. The linker
# reads each directory itself, not below it. Each is a line `library-dir  <dir>`, or
# `missing-library-dir  <dir>` where it does not exist, and each file or link directly in one that
# no package owns (dpkg-query -S) is hashed by its path; a package's library there is its
# package's file, which the digest's packages hash as they hash every program's libraries.
: > "$work/library-dirs"
if [ -n "$gcc" ]; then
  status=0
  listed=$("$gcc" -print-search-dirs 2>&1) || status=$?
  if [ "$status" -ne 0 ]; then
    echo "platform-identity: $gcc -print-search-dirs exited $status, so its library directories are unknown: $listed" >&2
    exit 1
  fi
  sed -n 's/^libraries: =//p' <<< "$listed" | tr ':' '\n' | sed '/^$/d' |
    xargs -d '\n' -r realpath -m | sort -u > "$work/library-dirs"
fi
: > "$work/library-found"
while read -r dir; do
  if [ -d "$dir" ]; then
    echo "library-dir  $dir" >> "$work/files"
    find "$dir" -maxdepth 1 \( -type f -o -type l \) -print >> "$work/library-found"
  else
    echo "missing-library-dir  $dir" >> "$work/files"
  fi
done < "$work/library-dirs"
sort -u "$work/library-found" -o "$work/library-found"
# Each under both spellings /usr-merge gives it, as the candidates above are asked.
while read -r file; do
  printf '%s\n' "$file"
  case $file in /usr/*) printf '%s\n' "${file#/usr}" ;; *) printf '/usr%s\n' "$file" ;; esac
done < "$work/library-found" > "$work/library-asked"
# shellcheck disable=SC2016 # the script's $@ and $status are its own, expanded by its sh.
if ! xargs -d '\n' -r sh -c 'dpkg-query -S "$@"; status=$?; [ "$status" -le 1 ] || exit 255' sh \
  < "$work/library-asked" > "$work/library-owners" 2> "$work/dpkg-error"; then
  dpkg_failed "-S" "exited 2 or more"
fi
sed -n 's/^.*: \(\/.*\)$/\1/p' "$work/library-owners" | while read -r path; do
  printf '%s\n' "$path"
  case $path in /usr/*) printf '%s\n' "${path#/usr}" ;; *) printf '/usr%s\n' "$path" ;; esac
done | sort -u > "$work/library-owned"
comm -23 "$work/library-found" "$work/library-owned" > "$work/library-unowned"
awk '{ at = index($0, "  "); print substr($0, at + 2) }' "$work/files" | sort -u > "$work/hashed"
: > "$work/search-regular"
: > "$work/search-links"
while read -r dir; do
  if [ -d "$dir" ]; then
    echo "search-dir  $dir" >> "$work/files"
    find "$dir" -type f -print >> "$work/search-regular"
    find "$dir" -type l -printf 'link:%l  %p\n' >> "$work/search-links"
  else
    echo "missing-dir  $dir" >> "$work/files"
  fi
done < "$work/search-dirs"
# A file the lines above already hash is left to them; the rest is hashed over the runner's CPUs.
{
  sort -u "$work/search-regular" | comm -23 - "$work/hashed" |
    xargs -d '\n' -r -P "$(nproc)" -n 256 sha256sum
  awk 'NR == FNR { hashed[$0] = 1; next } { at = index($0, "  "); if (!(substr($0, at + 2) in hashed)) print }' \
    "$work/hashed" "$work/search-links"
  # The unowned files of the library directories, but one a line above already hashes.
  comm -23 "$work/library-unowned" "$work/hashed" | while read -r file; do
    if [ -L "$file" ]; then
      printf 'link:%s  %s\n' "$(readlink "$file")" "$file"
    else
      sha256sum "$file"
    fi
  done
  grep '^absent ' "$work/programs" || true
  [ -e "$work/absent" ] && sort -u "$work/absent" || true
} >> "$work/files"
{ [ -e "$work/absent" ] && sed 's/^absent-package /absent-package:/; s/$/ - 0 -/' "$work/absent" || true; } >> "$work/package-digests"
sort -u -k2 "$work/files" -o "$work/files"

digest=$(sha256sum < "$work/files" | cut -c1-64)
if [ -n "$manifest" ]; then
  cp "$work/files" "$manifest/files.txt"
  cp "$work/package-digests" "$manifest/packages.txt"
  cp "$work/programs" "$manifest/programs.txt"
fi
echo "LEGION_PLATFORM=$digest"
