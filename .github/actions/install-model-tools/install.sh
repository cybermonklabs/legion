#!/usr/bin/env bash
# .github/actions/install-model-tools/install.sh [--java] <tools dir>
#
# The action and public models tools/run commands prepare Conftest before running this script.
# Direct use: conftest=$(bash .github/actions/install-model-tools/prepare-conftest.sh <private cache>)
# then CI_TOOLS_CONFTEST="$conftest" bash .github/actions/install-model-tools/install.sh <tools dir>.
# Use Linux (x86_64 or aarch64), GNU coreutils, bash 4.2+, curl, tar, jq, util-linux flock and
# Python 3 with PyYAML; a missing one is refused before any cached install is reused.
# This script installs Quint and its Rust evaluator. With --java, it also installs the Temurin JRE and Apalache.
# Each tool comes from its row of .github/ci-tools.yaml through ci_tools_fetch, which checks the pinned digest.
# Quint downloads its evaluator and Apalache without checking a checksum when it cannot find them.
# This script puts them where Quint looks: $QUINT_HOME/rust-evaluator-v<version>
# and $QUINT_HOME/apalache-dist-<version>/apalache.
#
# Standard output holds only NAME=value lines (QUINT, QUINT_VERSION, QUINT_HOME,
# QUINT_EVALUATOR_VERSION, and with --java JAVA_HOME and APALACHE_VERSION), so a caller can append
# it to $GITHUB_ENV; every other line goes to standard error. A row already installed from the
# same digest is not fetched again. Writers of one canonical destination take an exclusive
# flock(1) lock on the regular file <destination>.lock, waiting at most publication_lock_timeout
# (300 seconds), and recheck the marker and the complete footprint under it, so a waiting writer
# reuses a complete tree without replacing it. The lock belongs to the open descriptor, which
# every child of the writer inherits: the kernel releases it only when the last process holding
# it ends, so a killed writer's surviving child still excludes the next writer, and a writer that
# died leaves nothing to remove. No writer removes or replaces a lock file; one that is not a
# regular file is refused and left in place. This script never runs Java.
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

if [[ $(uname -s) != Linux ]]; then
  printf 'install-model-tools: Linux is required\n' >&2
  exit 1
fi
if (( BASH_VERSINFO[0] < 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] < 2) )); then
  printf 'install-model-tools: bash 4.2 or later is required\n' >&2
  exit 1
fi

missing=()
for command_name in curl sha256sum tar jq python3 flock; do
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

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$script_dir/../../.." && pwd -P)
# Check and fetch from the same checkout manifest, not from the helper's test override.
export CI_TOOLS_MANIFEST="$root/.github/ci-tools.yaml"
# shellcheck source=.github/scripts/ci-tools.sh
source "$root/.github/scripts/ci-tools.sh"
if [[ ${CI_TOOLS_CONFTEST:-} != /* || ! -f ${CI_TOOLS_CONFTEST:-} || ! -x ${CI_TOOLS_CONFTEST:-} ]]; then
  printf 'install-model-tools: CI_TOOLS_CONFTEST must name the absolute executable from prepare-conftest.sh\n' >&2
  exit 1
fi
pairing_work=$(mktemp -d)
trap 'rm -rf -- "$pairing_work"' EXIT
pairing_status=0
# Keep native path identities canonical without changing caller-relative target resolution.
(
  cd -- "$root"
  "$CI_TOOLS_CONFTEST" test --combine --no-color --show-builtin-errors --output json \
    --namespace ci_tools.pairing --policy rules/conftest/quint-pairing .github/ci-tools.yaml
) > "$pairing_work/verdict.json" 2> "$pairing_work/stderr" || pairing_status=$?
cat -- "$pairing_work/stderr" >&2
if ! jq -e '
  type == "array" and length > 0 and
  all(.[]; type == "object" and .namespace == "ci_tools.pairing" and
    (.successes | type == "number" and . >= 0 and floor == .) and
    (.failures == null or (.failures | type == "array" and all(.[]; type == "object" and (.msg | type == "string")))) and
    (.warnings == null or (.warnings | type == "array" and all(.[]; type == "object" and (.msg | type == "string")))) and
    (.exceptions == null or (.exceptions | type == "array" and length == 0))) and
  ([.[] | .successes + ((.failures // [])|length) + ((.warnings // [])|length)] | add) > 0
' "$pairing_work/verdict.json" > /dev/null 2>&1; then
  printf 'install-model-tools: pairing evaluation failed (status %s): unreadable input/policy, malformed report, wrong ci_tools.pairing namespace, builtin error or zero evaluated rules\n' "$pairing_status" >&2
  exit 1
fi
pairing_problems=$(jq '[.[].failures[]?] | length' "$pairing_work/verdict.json")
if [[ ( $pairing_status != 0 && ! ( $pairing_status == 1 && $pairing_problems -gt 0 ) ) ||
      ( $pairing_status == 0 && $pairing_problems -gt 0 ) ]]; then
  printf 'install-model-tools: pairing evaluation failed with process status %s, not a domain denial\n' "$pairing_status" >&2
  exit 1
fi
jq -r '.[].warnings[]?.msg' "$pairing_work/verdict.json" >&2
if [[ $pairing_problems -gt 0 ]]; then
  jq -r '.[].failures[].msg' "$pairing_work/verdict.json" >&2
  printf 'install-model-tools: Quint release pairing denied by ci_tools.pairing\n' >&2
  exit 1
fi
rm -rf -- "$pairing_work"
trap - EXIT

# Only a newly created leaf gets mode 0755; existing directories retain their modes.
# shellcheck disable=SC2174
mkdir -p -m 0755 -- "$1"
tools_dir=$(cd -- "$1" && pwd -P)
quint_home="$tools_dir/quint-home"

# Install one row while holding its canonical destination's publication lock. The staging
# directory and destination share a parent so the final move publishes the complete payload and
# marker in one rename.
install_row() (
  local row=$1 version=$2 dest=$3 executable=$4 required_file=${5:-}
  local digest marker stage='' payload lock lock_fd lock_status=0
  local -r publication_lock_timeout=300 lock_timed_out=124
  digest=$(ci_tools_digest "$row")
  marker=".ci-tools-$row"
  complete_install() {
    [[ -x "$1/$executable" && ( -z "$required_file" || -f "$1/$required_file" ) ]]
  }
  log_install() {
    printf 'install-model-tools: %s %s sha256 %s: %s\n' "$row" "$version" "$digest" "$1" >&2
  }
  dest=$(realpath -m -- "$dest")
  if [[ -f "$dest/$marker" && $(<"$dest/$marker") == "$digest" ]] && complete_install "$dest"; then
    log_install 'existing-install, already installed; nothing to install'
    return 0
  fi

  mkdir -p -- "${dest%/*}"
  lock="$dest.lock"
  cleanup_install() {
    [[ -z $stage ]] || rm -rf -- "$stage"
  }
  trap cleanup_install EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  trap 'exit 129' HUP
  # A lock file is never removed or replaced: a writer that locked a new inode at the same path
  # would not exclude a writer still holding, or waiting on, the old one. Anything but a regular
  # file is refused before it is opened, since opening a FIFO blocks and opening a symlink
  # follows it; the opened descriptor must then still be the regular file at the path.
  if [[ -L $lock || ( -e $lock && ! -f $lock ) ]]; then
    log_install "publication lock $lock is not a regular file; it is left in place"
    return 1
  fi
  # Append mode creates a missing lock file and never truncates one.
  if ! exec {lock_fd}>>"$lock" || [[ ! -f /dev/fd/$lock_fd || -L $lock || ! /dev/fd/$lock_fd -ef $lock ]]; then
    log_install "cannot open publication lock $lock as a regular file"
    return 1
  fi
  # flock(1) locks the open file description this subshell holds, so the lock outlives the flock
  # process and is held while any process holding the descriptor lives, the fetch and the final
  # move among them. Stay inside the Go launcher's 30-minute context and the fallback action's
  # 11-minute step.
  flock -w "$publication_lock_timeout" -E "$lock_timed_out" "$lock_fd" || lock_status=$?
  if (( lock_status == lock_timed_out )); then
    log_install "timed out after $publication_lock_timeout seconds waiting for publication lock $lock"
    return 1
  elif (( lock_status != 0 )); then
    log_install "flock exited $lock_status on publication lock $lock"
    return 1
  fi
  if [[ -f "$dest/$marker" && $(<"$dest/$marker") == "$digest" ]] && complete_install "$dest"; then
    log_install 'existing-install, already installed; nothing to install'
    return 0
  fi
  stage=$(mktemp -d "${dest%/*}/.$row.XXXXXX")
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

printf 'QUINT=%s\nQUINT_VERSION=%s\nQUINT_HOME=%s\nQUINT_EVALUATOR_VERSION=%s\n' \
  "$quint_dir/quint" "$quint_version" "$quint_home" "$evaluator_version"
if [[ $with_java == true ]]; then
  printf 'JAVA_HOME=%s\nAPALACHE_VERSION=%s\n' "$java_home" "$apalache_version"
fi
