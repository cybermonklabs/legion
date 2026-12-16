#!/usr/bin/env bash
# .github/actions/install-model-tools/install.sh [--java] [--patched-compile] <tools dir>
#
# The action beside this script runs it in CI. To install the tools yourself, pass a directory of your choice.
# To install, use Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.
# This script installs Quint and its Rust evaluator. With --java, it also installs the Temurin JRE and Apalache.
# Each tool comes from its row of .github/ci-tools.yaml through ci_tools_fetch, which checks the pinned digest.
# Quint downloads its evaluator and Apalache without checking a checksum when it cannot find them.
# This script puts them where Quint looks: $QUINT_HOME/rust-evaluator-v<version>
# and $QUINT_HOME/apalache-dist-<version>/apalache.
#
# With --patched-compile, it also installs the patched compile: Quint's npm package, the row quint-npm, at the
# version of the quint row, with quint-0.35.0-compact-export.patch beside this script applied. Stock Quint 0.35.0
# writes its TLA+ export as one string, and plan-workflow's model makes a string longer than V8 allows
# (quint-co/quint#2046); the patch writes that output in parts. The package ships no lockfile, and its dependencies
# are ranges (`@grpc/grpc-js ^1.11.1`, `tar ^7.5.13`), so an install from them alone would resolve another tree as
# new versions come out. So quint-0.35.0-package-lock.json beside this script pins that tree: npm wrote it once, for
# the patched package.json, with `npm install --package-lock-only --omit=dev --ignore-scripts`; it holds the
# development dependencies too, since `npm ci` refuses a lockfile that does not match package.json, and installs
# none of them. The install copies it into the package as package-lock.json and runs `npm ci --omit=dev
# --ignore-scripts` there, which installs exactly the locked tree, checks each package's integrity hash, and runs no
# script of any package, so the package's prebuilt dist/ stays as the patch left it; then it refuses the install
# where a patched file's SHA-256 is not the one patched-files.sha256 beside this script gives. It writes
# quint-tlc-compile, which runs the package's command line on Node with a heap of 8 GiB:
# the patched compile of plan-workflow's model held about 4.3 GiB at its peak in a build Job.
# .github/scripts/quint-check.sh runs it for `quint compile --target=tlaplus` alone, and every other Quint command
# keeps the standalone Quint. It needs node, npm and git on PATH.
#
# Standard output holds only NAME=value lines (QUINT, QUINT_VERSION, QUINT_HOME,
# QUINT_EVALUATOR_VERSION, with --java JAVA_HOME and APALACHE_VERSION, and with --patched-compile
# QUINT_TLC_COMPILE), so a caller can append it to $GITHUB_ENV; every other line goes to standard
# error. A row already installed from the same digest is not fetched again, and the patched compile
# is not installed again from the same digest, patch and checksums. This script never runs Java.
set -euo pipefail

with_java=false
with_patched_compile=false
while [[ ${1:-} == --java || ${1:-} == --patched-compile ]]; do
  if [[ $1 == --java ]]; then with_java=true; else with_patched_compile=true; fi
  shift
done
if [[ $# != 1 || -z ${1:-} || $1 == --* || $1 == *$'\n'* || $1 == *$'\r'* ]]; then
  printf 'Usage: %s [--java] [--patched-compile] <tools dir>\n' "$0" >&2
  exit 2
fi

if [[ $(uname -s) != Linux ]]; then
  printf 'install-model-tools: Linux is required\n' >&2
  exit 1
fi
if (( BASH_VERSINFO[0] < 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] < 2) )); then
  printf 'install-model-tools: bash 4.2 or later is required\n' >&2
  exit 1
fi

missing=()
prerequisites=(curl sha256sum tar python3)
if [[ $with_patched_compile == true ]]; then prerequisites+=(node npm git); fi
for command_name in "${prerequisites[@]}"; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    missing+=("$command_name")
  fi
done
if command -v python3 >/dev/null 2>&1 && ! python3 -B -c 'import yaml' >/dev/null 2>&1; then
  missing+=('PyYAML (python3 import yaml)')
fi
if [[ -n ${missing[0]-} ]]; then
  printf 'install-model-tools: missing prerequisites: %s\n' "${missing[*]}" >&2
  exit 1
fi

machine=$(uname -m)
case "$machine" in
  x86_64)
    quint_row=quint
    evaluator_row=quint-evaluator
    jre_row=temurin-jre
    ;;
  aarch64)
    quint_row=quint-aarch64
    evaluator_row=quint-evaluator-aarch64
    jre_row=temurin-jre-aarch64
    ;;
  *)
    printf 'install-model-tools: .github/ci-tools.yaml has no Quint row for %s\n' "$machine" >&2
    exit 1
    ;;
esac
apalache_row=apalache

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# Refuse different patch bytes before any install is fetched or an existing patched install is accepted.
if [[ $with_patched_compile == true ]]; then
  expected_patch_sha256=9a3dfb56bb37c7da84f3202f0ea4244ad03f7c34919a211c1e2ddcb06a4878cf
  patch_sha256=$(sha256sum -- "$script_dir/quint-0.35.0-compact-export.patch" | cut -d ' ' -f 1)
  if [[ $patch_sha256 != "$expected_patch_sha256" ]]; then
    printf 'install-model-tools: compiler patch SHA-256 mismatch: expected %s, got %s\n' \
      "$expected_patch_sha256" "$patch_sha256" >&2
    exit 1
  fi
fi
# Check and fetch from the same checkout manifest, not from the helper's test override.
export CI_TOOLS_MANIFEST="$script_dir/../../ci-tools.yaml"
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/../../scripts/ci-tools.sh"
pairing_stderr=$(mktemp)
trap 'rm -f -- "$pairing_stderr"' EXIT
if ! pairing=$(ci_tools_check_quint_pairing "$CI_TOOLS_MANIFEST" 2>"$pairing_stderr"); then
  printf 'install-model-tools: cannot check the Quint release pairing\n' >&2
  cat -- "$pairing_stderr" >&2
  exit 1
fi
rm -f -- "$pairing_stderr"
trap - EXIT
if [[ -n $pairing ]]; then
  while IFS=$'\t' read -r _ _ problem; do
    printf 'install-model-tools: %s: %s\n' "$CI_TOOLS_MANIFEST" "$problem" >&2
  done <<<"$pairing"
  exit 1
fi

mkdir -p -m 0755 -- "$1"
tools_dir=$(cd -- "$1" && pwd -P)
quint_home="$tools_dir/quint-home"

# Install one row. The staging directory and destination share a parent so the final move
# publishes the complete payload and its marker in one rename.
install_row() (
  local row=$1 version=$2 dest=$3 executable=$4 required_file=${5:-}
  local digest marker stage payload
  digest=$(ci_tools_digest "$row")
  marker=".ci-tools-$row"
  complete_install() {
    [[ -x "$1/$executable" && ( -z "$required_file" || -f "$1/$required_file" ) ]]
  }
  log_install() {
    printf 'install-model-tools: %s %s sha256 %s: %s\n' "$row" "$version" "$digest" "$1" >&2
  }
  if [[ -f "$dest/$marker" && $(<"$dest/$marker") == "$digest" ]] && complete_install "$dest"; then
    log_install 'existing-install, already installed; nothing to install'
    return 0
  fi

  mkdir -p -- "${dest%/*}"
  stage=$(mktemp -d "${dest%/*}/.$row.XXXXXX")
  trap 'rm -rf -- "$stage"' EXIT
  ci_tools_fetch "$row" "$stage/asset" >&2 || return

  payload="$stage/payload"
  mkdir -- "$payload"
  if [[ $row == "$quint_row" ]]; then
    chmod 0755 -- "$stage/asset"
    mv -- "$stage/asset" "$payload/quint"
  else
    tar -xzf "$stage/asset" -C "$payload"
    if [[ $row == "$jre_row" ]]; then
      local top=("$payload"/jdk-*-jre)
      if [[ ${#top[@]} != 1 || ! -d ${top[0]} ]]; then
        log_install 'expected one JRE directory'
        return 1
      fi
      payload=${top[0]}
    fi
  fi
  if ! complete_install "$payload"; then
    log_install 'release asset is missing the expected files'
    return 1
  fi
  printf '%s\n' "$digest" > "$payload/$marker"
  rm -rf -- "$dest"
  mv -T -- "$payload" "$dest"
)

# Install the patched compile at <dest>: the package of the quint-npm row with the patch applied, its runtime
# dependencies as the lockfile pins them, and quint-tlc-compile. The marker holds the row's digest and the SHA-256 of
# the patch, of patched-files.sha256 and of the lockfile, so that a change to any of them installs it again, and an
# install is used again only where its patched files still have their SHA-256. The staging directory and
# destination share a parent, as install_row's do, so the final move publishes the whole install in one rename.
install_patched_compile() (
  local dest=$1 version=$2
  local patch_file="$script_dir/quint-0.35.0-compact-export.patch" checksums="$script_dir/patched-files.sha256"
  local lockfile="$script_dir/quint-0.35.0-package-lock.json"
  local digest stage package
  digest="$(ci_tools_digest quint-npm) $patch_sha256"
  digest+=" $(sha256sum -- "$checksums" | cut -d ' ' -f 1) $(sha256sum -- "$lockfile" | cut -d ' ' -f 1)"
  log_install() {
    printf 'install-model-tools: quint-npm %s, patched: %s\n' "$version" "$1" >&2
  }
  if [[ -f $dest/.ci-tools-quint-npm && $(<"$dest/.ci-tools-quint-npm") == "$digest" &&
    -x $dest/quint-tlc-compile ]] && (cd -- "$dest/package" && sha256sum --check --quiet -- "$checksums" >&2); then
    log_install 'existing-install, already installed; nothing to install'
    return 0
  fi

  mkdir -p -- "${dest%/*}"
  stage=$(mktemp -d "${dest%/*}/.quint-npm.XXXXXX")
  trap 'rm -rf -- "$stage"' EXIT
  ci_tools_fetch quint-npm "$stage/quint.tgz" >&2 || return
  mkdir -- "$stage/payload"
  tar -xzf "$stage/quint.tgz" -C "$stage/payload"
  package="$stage/payload/package"
  if [[ ! -f $package/package.json ]]; then
    log_install 'the package tarball holds no package/package.json'
    return 1
  fi
  # Keep patch paths relative to the extracted package, independent of any enclosing checkout
  # or inherited Git context.
  (
    cd -- "$package" &&
      unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_PREFIX &&
      GIT_CEILING_DIRECTORIES="$stage/payload" git apply -p1 -- "$patch_file" >&2
  )
  cp -- "$lockfile" "$package/package-lock.json"
  (cd -- "$package" && npm ci --omit=dev --ignore-scripts --no-audit --no-fund >&2)
  if ! (cd -- "$package" && sha256sum --check -- "$checksums" >&2); then
    log_install "a patched file's SHA-256 is not the one $checksums gives"
    return 1
  fi
  printf '#!/usr/bin/env bash\nexec node --max-old-space-size=8192 %q "$@"\n' "$dest/package/dist/src/cli.js" \
    >"$stage/payload/quint-tlc-compile"
  chmod 0755 -- "$stage/payload/quint-tlc-compile"
  printf '%s\n' "$digest" >"$stage/payload/.ci-tools-quint-npm"
  rm -rf -- "$dest"
  mv -T -- "$stage/payload" "$dest"
  log_install "installed at $dest"
)

# Read rows in this shell so command substitutions and install_row inherit the cache.
ci_tools_digest "$quint_row" >/dev/null
ci_tools_digest "$evaluator_row" >/dev/null
quint_version=$(ci_tools_field "$quint_row" version)
evaluator_version=$(ci_tools_field "$evaluator_row" version)
quint_dir="$tools_dir/quint-$quint_version"
install_row "$quint_row" "$quint_version" "$quint_dir" quint
install_row "$evaluator_row" "$evaluator_version" "$quint_home/rust-evaluator-v$evaluator_version" quint_evaluator

if [[ $with_java == true ]]; then
  ci_tools_digest "$jre_row" >/dev/null
  ci_tools_digest "$apalache_row" >/dev/null
  jre_version=$(ci_tools_field "$jre_row" version)
  apalache_version=$(ci_tools_field "$apalache_row" version)
  java_home="$tools_dir/jre-$jre_version"
  install_row "$jre_row" "$jre_version" "$java_home" bin/java
  install_row "$apalache_row" "$apalache_version" "$quint_home/apalache-dist-$apalache_version" \
    apalache/bin/apalache-mc apalache/lib/apalache.jar
fi

if [[ $with_patched_compile == true ]]; then
  ci_tools_digest quint-npm >/dev/null
  npm_version=$(ci_tools_field quint-npm version)
  patched_dir="$tools_dir/quint-npm-$npm_version"
  install_patched_compile "$patched_dir" "$npm_version"
fi

printf 'QUINT=%s\nQUINT_VERSION=%s\nQUINT_HOME=%s\nQUINT_EVALUATOR_VERSION=%s\n' \
  "$quint_dir/quint" "$quint_version" "$quint_home" "$evaluator_version"
if [[ $with_java == true ]]; then
  printf 'JAVA_HOME=%s\nAPALACHE_VERSION=%s\n' "$java_home" "$apalache_version"
fi
if [[ $with_patched_compile == true ]]; then
  printf 'QUINT_TLC_COMPILE=%s\n' "$patched_dir/quint-tlc-compile"
fi
