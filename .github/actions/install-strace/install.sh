#!/usr/bin/env bash
# Version 6.8 alone cannot identify the corrected recorder.
# source.json's patches hold only the upstream C fix, so the parser sees no unrelated output changes.
set -euo pipefail

mode=install
if [[ ${1:-} == --identity && $# == 1 ]]; then
  mode=identity
  shift
elif [[ ${1:-} == --check ]]; then
  mode=check
  shift
fi
if [[ $mode != identity && ( $# != 1 || -z ${1:-} || $1 == --* || $1 == *$'\n'* || $1 == *$'\r'* ) ]]; then
  printf 'Usage: %s <dest-dir> | --check <dest-dir> | --identity\n' "$0" >&2
  exit 2
fi

fail() {
  printf 'install-strace: %s\n' "$*" >&2
  exit 1
}
os=$(uname -s)
[[ $os == Linux ]] || fail 'Linux is required'
if (( BASH_VERSINFO[0] < 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] < 2) )); then
  fail 'bash 4.2 or later is required'
fi
for tool in gcc ldd sha256sum python3; do
  command -v "$tool" >/dev/null 2>&1 || fail "missing prerequisite: $tool"
done

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
field() {
  python3 -B -c 'import json, sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$script_dir/source.json" "$1"
}
sha256() {
  local result
  result=$(sha256sum -- "$1")
  printf '%s\n' "${result%% *}"
}
verify_sha256() {
  [[ -n $2 && $(sha256 "$1") == "$2" ]] || fail "SHA-256 verification failed for $1; expected $2"
}
# One "<file> <sha256>" line for each entry of source.json's patches, in their order.
listed=$(python3 -B -c 'import json, sys; [print(p["file"], p["sha256"]) for p in json.load(open(sys.argv[1]))["patches"]]' "$script_dir/source.json") ||
  fail "$script_dir/source.json holds no patches list"
input_files=(source.json install.sh)
patches=()
while read -r file hash; do
  [[ -n $file ]] || continue
  [[ $file != */* ]] || fail "source.json names a patch outside its own directory: $file"
  verify_sha256 "$script_dir/$file" "$hash"
  patches+=("$script_dir/$file")
  input_files+=("$file")
done <<<"$listed"
inputs_hash=$(cd -- "$script_dir" && sha256sum -- "${input_files[@]}" | sha256sum)
inputs_hash=${inputs_hash%% *}
recipe_hash=$(sha256 "$script_dir/install.sh")
gcc_version=$(gcc --version)
libc_version=$(ldd --version)
platform_fields=("os=$os" "arch=$(uname -m)" "gcc=${gcc_version%%$'\n'*}" "libc=${libc_version%%$'\n'*}")
if [[ -v ImageOS ]]; then platform_fields+=("ImageOS=$ImageOS"); fi
if [[ -v ImageVersion ]]; then platform_fields+=("ImageVersion=$ImageVersion"); fi
platform=$(python3 -B -c 'import json, sys; print(json.dumps(dict(f.split("=", 1) for f in sys.argv[1:]), sort_keys=True))' "${platform_fields[@]}")
platform_hash=$(printf '%s\n' "$platform" | sha256sum)
# 32 hex digits, not 64: .github/scripts/cache-superseded.sh's hash mode reads every 64-hex part of
# a key as the inputs hash, and this part must keep another runner image's entry apart.
platform_hash=${platform_hash:0:32}
if [[ $mode == identity ]]; then
  printf 'platform=%s\ninputs=%s\n' "$platform_hash" "$inputs_hash"
  exit 0
fi

name=$(basename -- "$1")
[[ $name != . && $name != .. && $name != / ]] || fail "not an install directory: $1"
parent=$(dirname -- "$1")
mkdir -p -- "$parent"
parent=$(cd -- "$parent" && pwd -P)
dest="$parent/$name"
binary="$dest/bin/strace"
[[ ! -L $dest ]] || fail "$dest is a symbolic link"
identity() {
  python3 -B - "$script_dir/source.json" "$inputs_hash" "$recipe_hash" "$platform" "$1" <<'PY'
import json
import sys

source, inputs, recipe, platform, binary = sys.argv[1:]
print(json.dumps({
    "source": json.load(open(source)),
    "inputs_sha256": inputs,
    "recipe_sha256": recipe,
    "platform": json.loads(platform),
    "binary_sha256": binary,
}, indent=2, sort_keys=True))
PY
}

reused=false
if [[ -f $binary && -x $binary && -f $dest/install-identity.json ]]; then
  binary_hash=$(sha256 "$binary")
  expected=$(identity "$binary_hash")
  if [[ $(<"$dest/install-identity.json") == "$expected" ]]; then
    reused=true
    printf 'install-strace: %s matches its install-identity.json\n' "$binary" >&2
  fi
fi
if [[ $reused == false ]]; then
  [[ $mode == install ]] || fail "$dest/install-identity.json is not this recipe's, this platform's and its binary's identity"
  # Replace only a directory this script published, so a mistyped argument deletes nothing.
  if [[ -e $dest && ! -f $dest/install-identity.json ]]; then
    [[ -d $dest && -z $(find "$dest" -mindepth 1 -maxdepth 1 -print -quit) ]] ||
      fail "$dest holds files and no install-identity.json"
  fi
  for tool in curl tar xz patch make install; do
    command -v "$tool" >/dev/null 2>&1 || fail "missing prerequisite: $tool"
  done
  # shellcheck source=.github/scripts/ci-tools.sh
  source "$script_dir/../../scripts/ci-tools.sh"
  work=$(mktemp -d "$parent/.$name.XXXXXX")
  trap 'rm -rf -- "$work"' EXIT
  stage="$work/install"
  mkdir -- "$work/source"
  archive="$work/source.tar.xz"
  archive_url=$(field archive_url)
  archive_size=$(field archive_size)
  archive_sha256=$(field archive_sha256)
  source_dir="$work/source/strace-$(field version)"
  printf 'install-strace: building %s\n' "$archive_url" >&2
  ci_tools_curl "$archive" 60 "$archive_url" --proto '=https' --proto-redir '=https' --max-filesize "$archive_size" ||
    fail "could not download $archive_url (curl exit $?)"
  [[ $(stat -c %s -- "$archive") == "$archive_size" ]] || fail "$archive_url is not $archive_size bytes"
  verify_sha256 "$archive" "$archive_sha256"
  tar -xJf "$archive" -C "$work/source" >&2
  for patch in ${patches[@]+"${patches[@]}"}; do
    patch --directory="$source_dir" -p1 --batch --forward --fuzz=0 <"$patch" >&2
  done
  (
    cd -- "$source_dir"
    # The compiler whose version the identity records. No -g: debug info would hold this run's
    # random build directory, and the build-id hashes it, so two builds of one recipe would differ
    # and change the key of every test of ci.yaml's test-x86_64 legs (LEGION_RUNNER_TOOLS hashes
    # this binary).
    CC=gcc CFLAGS=-O2 ./configure --prefix="$stage" --enable-mpers=no --enable-stacktrace=no --with-libselinux=no
    make -j2 SUBDIRS="bundled src"
    install -D -m 0755 src/strace "$stage/bin/strace"
    "$stage/bin/strace" -V
  ) >&2
  binary_hash=$(sha256 "$stage/bin/strace")
  identity "$binary_hash" >"$stage/install-identity.json"
  rm -rf -- "$dest"
  mv -T -- "$stage" "$dest"
fi
printf 'LEGION_PREPUSH_STRACE=%s\nLEGION_PREPUSH_STRACE_SHA256=%s\n' "$binary" "$binary_hash"
