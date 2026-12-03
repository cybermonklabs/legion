#!/usr/bin/env bash
# The part of the INFRA-7577 diagnostics that runs INSIDE the CI Postgres service container, as root.
# diag-end.sh copies this file into the container (`docker cp`) and runs it with `docker exec -u root`.
#
# Usage: diag-container.sh install
#        diag-container.sh core <core file>
#        diag-container.sh lines <core file> <address>...
#
# install  installs gdb, binutils and curl from Debian; fetches the container's own dbgsym packages
#          (postgresql-<major>-dbgsym and postgresql-<major>-jit-dbgsym, for `dpkg --print-architecture`
#          and the PG_VERSION the image names) from apt-archive.postgresql.org; unpacks both into /
#          with `dpkg -x`, where gdb and addr2line look for debug files; and proves with `readelf -n`
#          that each package holds the debug file of the build id that the image's postgres and
#          llvmjit.so carry. It prints one line per object:
#            diag-debug: object=<path> build_id=<id> package=<file> debug=<debug file>
#          and, for each other .so of the server's library directory that the packages hold a debug
#          file for (plpgsql.so among them), a line without the package:
#            diag-debug: object=<path> build_id=<id> debug=<debug file>
# core     prints what gdb shows for one core file: `bt full`, `info sharedlibrary`,
#          `p *TopTransactionResourceOwner`, `p *CurrentResourceOwner`. An error from one command
#          (a null resource owner prints `Cannot access memory at address 0x0`) does not stop the next.
# lines    prints `info line *<address>` for each absolute address, resolved through the core of the
#          same process (the addresses of bt-symbolize.py's `call=`).
#
# Run `diag-container.sh install` before `core` and `lines`: gdb is installed there.
set -euo pipefail

major=${PG_MAJOR:-18}
postgres=/usr/lib/postgresql/${major}/bin/postgres
llvmjit=/usr/lib/postgresql/${major}/lib/llvmjit.so
debug_dir=/usr/lib/debug

fail() {
  echo "diag-debug: $*" >&2
  exit 1
}

# The GNU build id of an ELF file (an object or a debug file).
build_id() {
  readelf -n "$1" 2>/dev/null | awk '/Build ID:/ { print $3; exit }' || true
}

# check_package <deb> <object>: <deb> lists the build id of <object> and holds its debug file,
# and that file carries the same build id.
check_package() {
  local deb=$1 object=$2 id listed debug found
  id=$(build_id "$object")
  [ -n "$id" ] || fail "${object} has no build id"
  listed=$(dpkg-deb -f "$deb" Build-Ids)
  case " ${listed} " in
    *" ${id} "*) ;;
    *) fail "$(basename -- "$deb") does not list the build id ${id} of ${object}" ;;
  esac
  debug=${debug_dir}/.build-id/${id:0:2}/${id:2}.debug
  [ -f "$debug" ] || fail "${debug} is not in $(basename -- "$deb")"
  found=$(build_id "$debug")
  [ "$found" = "$id" ] || fail "${debug} has the build id ${found}, ${object} has ${id}"
  echo "diag-debug: object=${object} build_id=${id} package=$(basename -- "$deb") debug=${debug}"
}

# One line for each .so of the server's library directory, but llvmjit.so, that has a debug file.
module_debug_files() {
  local object id debug
  for object in "/usr/lib/postgresql/${major}/lib/"*.so; do
    if [ "$object" != "$llvmjit" ]; then
      id=$(build_id "$object")
      debug=${debug_dir}/.build-id/${id:0:2}/${id:2}.debug
      if [ -n "$id" ] && [ -f "$debug" ]; then
        echo "diag-debug: object=${object} build_id=${id} debug=${debug}"
      fi
    fi
  done
}

install_debug_tools() {
  local version=${PG_VERSION:?PG_VERSION of the image} arch package deb url
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  apt-get install -y -qq --no-install-recommends gdb binutils curl ca-certificates
  arch=$(dpkg --print-architecture)
  echo "diag-debug: architecture=${arch} version=${version} gdb=$(gdb --version | sed -n 1p)"
  for package in "postgresql-${major}-dbgsym" "postgresql-${major}-jit-dbgsym"; do
    deb=/tmp/${package}_${version}_${arch}.deb
    url=https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/postgresql-${major}/${package}_${version//+/%2B}_${arch}.deb
    curl -fsSL --retry 3 --retry-delay 5 -o "$deb" "$url"
    dpkg -x "$deb" /
  done
  check_package "/tmp/postgresql-${major}-dbgsym_${version}_${arch}.deb" "$postgres"
  check_package "/tmp/postgresql-${major}-jit-dbgsym_${version}_${arch}.deb" "$llvmjit"
  module_debug_files
}

core_report() {
  local core=${1:?the core file}
  echo "diag-core: ${core} $(stat -c '%s bytes, modified %y' "$core")"
  gdb -batch -nx -q \
    -ex 'echo diag-core: bt full\n' -ex 'bt full' \
    -ex 'echo diag-core: info sharedlibrary\n' -ex 'info sharedlibrary' \
    -ex 'echo diag-core: p *TopTransactionResourceOwner\n' -ex 'p *TopTransactionResourceOwner' \
    -ex 'echo diag-core: p *CurrentResourceOwner\n' -ex 'p *CurrentResourceOwner' \
    -ex 'echo diag-core: end\n' \
    "$postgres" "$core" 2>&1
}

core_lines() {
  local core=${1:?the core file} address
  local -a commands=()
  shift
  for address in "$@"; do
    commands+=(-ex "echo diag-line: ${address}\\n" -ex "info line *${address}")
  done
  gdb -batch -nx -q "${commands[@]}" -ex 'echo diag-line: end\n' "$postgres" "$core" 2>&1
}

main() {
  local mode=${1:-}
  shift || true
  case "$mode" in
    install) install_debug_tools ;;
    core) core_report "$@" ;;
    lines) core_lines "$@" ;;
    *)
      echo "usage: diag-container.sh install | core <core file> | lines <core file> <address>..." >&2
      exit 2
      ;;
  esac
}

# Sourcing the file defines the functions and runs nothing.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi
