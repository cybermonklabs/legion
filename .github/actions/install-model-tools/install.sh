#!/usr/bin/env bash
# .github/actions/install-model-tools/install.sh [--java] <tools dir>
#
# The one installer of the tools tests/models/models.py runs: Quint and its Rust evaluator, and
# with --java the Temurin JRE and Apalache's distribution, whose jar holds the TLC that
# `quint verify --backend=tlc` runs. Each comes from its row of .github/ci-tools.yaml through
# ci_tools_fetch, so CI (the action beside this script) and the command in a pod install the
# same pinned bytes. Quint downloads its evaluator and Apalache with no checksum when it does not
# find them, so this script puts both where Quint looks: $QUINT_HOME/rust-evaluator-v<version>
# and $QUINT_HOME/apalache-dist-<version>/apalache.
#
# Standard output holds only NAME=value lines (QUINT, QUINT_VERSION, QUINT_HOME,
# QUINT_EVALUATOR_VERSION, and with --java JAVA_HOME and APALACHE_VERSION), so a caller can append
# it to $GITHUB_ENV; every other line goes to standard error. A row already installed from the
# same digest is not fetched again. Java is installed here and never run: it runs only in a CI job
# or a build Job.
set -euo pipefail

with_java=false
if [[ ${1:-} == --java ]]; then
  with_java=true
  shift
fi
if [[ $# != 1 || -z ${1:-} || $1 == --* || $1 == *$'\n'* || $1 == *$'\r'* ]]; then
  printf 'Usage: %s [--java] <tools dir>\n' "$0" >&2
  exit 2
fi

machine=$(uname -m)
case "$machine" in
  x86_64)
    quint_row=quint
    evaluator_row=quint-evaluator
    jre_row=temurin-jre
    ;;
  aarch64 | arm64)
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
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/../../scripts/ci-tools.sh"

mkdir -p -- "$1"
tools_dir=$(cd -- "$1" && pwd -P)
quint_home="$tools_dir/quint-home"

# Install one row. The staging directory and destination share a parent so the final move
# publishes the complete payload and its marker in one rename.
install_row() (
  local row=$1 version=$2 dest=$3 executable=$4 required_file=${5:-}
  local digest marker stage payload fetch_status=0 line
  digest=$(ci_tools_digest "$row")
  marker=".ci-tools-$row"
  if [[ -f "$dest/$marker" && $(<"$dest/$marker") == "$digest" && -x "$dest/$executable" &&
        ( -z "$required_file" || -f "$dest/$required_file" ) ]]; then
    printf 'install-model-tools: %s %s sha256 %s: existing-install, already installed; nothing to install\n' \
      "$row" "$version" "$digest" >&2
    return 0
  fi

  mkdir -p -- "${dest%/*}"
  stage=$(mktemp -d "${dest%/*}/.$row.XXXXXX")
  trap 'rm -rf -- "$stage"' EXIT
  ci_tools_fetch "$row" "$stage/asset" > "$stage/fetch.log" 2>&1 || fetch_status=$?
  while IFS= read -r line; do
    printf 'install-model-tools: %s %s sha256 %s: %s\n' "$row" "$version" "$digest" "$line" >&2
  done < "$stage/fetch.log"
  if (( fetch_status != 0 )); then
    return "$fetch_status"
  fi

  payload="$stage/payload"
  mkdir -- "$payload"
  case "$row" in
    quint | quint-aarch64)
      install -m 0755 -- "$stage/asset" "$payload/quint"
      ;;
    *)
      tar -xzf "$stage/asset" -C "$payload"
      if [[ $row == temurin-jre || $row == temurin-jre-aarch64 ]]; then
        local top=("$payload"/jdk-*-jre)
        if [[ ${#top[@]} != 1 || ! -d ${top[0]} ]]; then
          printf 'install-model-tools: %s %s sha256 %s: expected one JRE directory\n' "$row" "$version" "$digest" >&2
          return 1
        fi
        payload=${top[0]}
      fi
      ;;
  esac
  if [[ ! -x "$payload/$executable" || ( -n "$required_file" && ! -f "$payload/$required_file" ) ]]; then
    printf 'install-model-tools: %s %s sha256 %s: release asset is missing the expected files\n' \
      "$row" "$version" "$digest" >&2
    return 1
  fi
  printf '%s\n' "$digest" > "$payload/$marker"
  rm -rf -- "$dest"
  mv -T -- "$payload" "$dest"
)

quint_version=$(ci_tools_field "$quint_row" version)
evaluator_version=$(ci_tools_field "$evaluator_row" version)
quint_dir="$tools_dir/quint-$quint_version"
install_row "$quint_row" "$quint_version" "$quint_dir" quint
install_row "$evaluator_row" "$evaluator_version" "$quint_home/rust-evaluator-v$evaluator_version" quint_evaluator

if [[ $with_java == true ]]; then
  jre_version=$(ci_tools_field "$jre_row" version)
  apalache_version=$(ci_tools_field "$apalache_row" version)
  java_home="$tools_dir/jre-$jre_version"
  install_row "$jre_row" "$jre_version" "$java_home" bin/java
  install_row "$apalache_row" "$apalache_version" "$quint_home/apalache-dist-$apalache_version" \
    apalache/bin/apalache-mc apalache/lib/apalache.jar
fi

printf 'QUINT=%s\nQUINT_VERSION=%s\nQUINT_HOME=%s\nQUINT_EVALUATOR_VERSION=%s\n' \
  "$quint_dir/quint" "$quint_version" "$quint_home" "$evaluator_version"
if [[ $with_java == true ]]; then
  printf 'JAVA_HOME=%s\nAPALACHE_VERSION=%s\n' "$java_home" "$apalache_version"
fi
