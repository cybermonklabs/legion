#!/usr/bin/env bash
# prepare-conftest.sh <private-prerequisite-cache>
# Bootstrap the architecture's pinned Conftest through ci_tools_fetch, without mise or an OCI
# client. Only a verified archive is cached; every invocation rechecks its bytes and derives
# the executable anew. Stdout is exactly one absolute executable path; diagnostics use stderr.
# The cache root must be owned and private, not a symlink, even with a trailing / or /. component.
set -euo pipefail
umask 077
if [[ $# != 1 || -z ${1:-} || $1 == --* || $1 == *$'\n'* || $1 == *$'\r'* ]]; then
  printf 'Usage: %s <private-prerequisite-cache>\n' "$0" >&2
  exit 2
fi
fail() { printf 'prepare-model-conftest: %s\n' "$*" >&2; exit 1; }
[[ $(uname -s) == Linux ]] || fail 'Linux is required'
case $(uname -m) in
  x86_64) row=conftest ;;
  aarch64|arm64) row=conftest-aarch64 ;;
  *) fail 'this architecture has no Conftest row in .github/ci-tools.yaml' ;;
esac
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
export CI_TOOLS_MANIFEST="$script_dir/../../ci-tools.yaml"
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/../../scripts/ci-tools.sh"
# Read in this shell so all subsequent field/fetch calls inherit the same row cache.
ci_tools_digest "$row" > /dev/null
digest=$(ci_tools_digest "$row")
cache=$1
# Strip only trailing separators and dot components. Resolving .. lexically would change
# filesystem semantics when an earlier component is a symlink.
while :; do
  case $cache in
    /) break ;;
    */) cache=${cache%/} ;;
    */.) cache=${cache%/.}; [[ -n $cache ]] || cache=/ ;;
    *) break ;;
  esac
done
mkdir -p -- "$cache"
[[ -d $cache && ! -L $cache && -O $cache ]] || fail 'the prerequisite cache must be a directory you own, not a symlink'
mode=$(stat -c '%a' -- "$cache")
(( (8#$mode & 0022) == 0 )) || fail 'the prerequisite cache must not be writable by group or others'
cache=$(cd -P -- "$cache" && pwd -P)
stage=$(mktemp -d "$cache/.prepare.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
archive="$cache/$row-$digest.tar.gz"
if [[ -e $archive || -L $archive ]]; then
  [[ -f $archive && ! -L $archive ]] || fail 'the cached Conftest archive must be a regular file, not a symlink'
  cp -- "$archive" "$stage/archive.tar.gz"
  ci_tools_verify "$row" "$stage/archive.tar.gz" verified-cache >&2
else
  ci_tools_fetch "$row" "$stage/archive.tar.gz" >&2
  # Publish only the verified archive, with no overwrite of an existing cache entry.
  # If a concurrent caller published the same verified regular file first, accept it;
  # a symlink, non-regular or differing file, or any other link failure still fails.
  if ! ln -T -- "$stage/archive.tar.gz" "$archive" 2> "$stage/ln.stderr"; then
    if [[ ! -f $archive || -L $archive ]] || ! cmp -s -- "$stage/archive.tar.gz" "$archive"; then
      cat -- "$stage/ln.stderr" >&2
      fail 'could not publish the verified Conftest archive without overwriting an existing entry'
    fi
  fi
fi
tar -xzf "$stage/archive.tar.gz" -C "$stage" conftest >&2
[[ -f $stage/conftest && ! -L $stage/conftest && -x $stage/conftest ]] || fail 'the verified archive has no executable top-level conftest member'
chmod 0755 -- "$stage/conftest"
executable="$cache/$row-$digest"
mv -T -- "$stage/conftest" "$executable"
printf '%s\n' "$executable"
