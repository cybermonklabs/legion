#!/usr/bin/env bash
# launchpad-check.sh <directory>
#
# tool-fallback.yaml's tool-fallback-arm-zsh job runs this daily: an install reads Launchpad only
# when the cache entry is missing and ports.ubuntu.com fails, so nothing else would notice it stop
# serving the pinned packages.
# why: .github/ci-notes/ci-job-tool-fallback.md#the-zsh-packages-second-source
. "$(dirname "${BASH_SOURCE[0]}")/../../scripts/ci-log-command.sh" || exit "$?"
set -euo pipefail
shopt -s inherit_errexit

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$here/../../scripts/ci-log-guard.sh"
if [[ $# != 1 || -z $1 ]]; then
  { printf 'launchpad-check: usage: launchpad-check.sh <directory>' | ci_log_command error || exit "$?"; }
  exit 1
fi
dir=$1
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
failed=0

verdict() {
  if [[ $2 == true ]]; then
    printf 'launchpad-check: PASS: %s\n' "$1" >&2
  else
    { printf 'launchpad-check: FAIL: %s' "$1" | ci_log_command error || exit "$?"; }
    failed=1
  fi
}

install() {
  local name=$1 into=$2
  shift 2
  set +e
  env -u CI_LOG_STEP_TOKEN_FILE -u CI_LOG_STEP_SINK -u CI_LOG_STEP_WRITER \
    INSTALL_ZSH_PORTS=http://127.0.0.1:1/ports "$@" bash "$here/install.sh" "$into" \
    > "$work/$name.out" 2> "$work/$name.err"
  status=$?
  set -e
  ci_log_guard sed "s/^/  $name: /" "$work/$name.err"
}

install served "$dir"
served=$(grep -c . "$work/served.out" || true)
from_launchpad=$(grep -c '^install-zsh: [^ ]*: https://launchpad\.net/[^ ]* served it, sha256 [0-9a-f]\{64\}$' "$work/served.err" || true)
verdict "with ports refused, install.sh exits 0 (it exited $status)" "$([[ $status == 0 ]] && echo true || echo false)"
verdict "and Launchpad served each of the $served packages it printed ($from_launchpad did)" \
  "$([[ $served -gt 0 && $from_launchpad == "$served" ]] && echo true || echo false)"

install wrong-address "$work/wrong-address" INSTALL_ZSH_LAUNCHPAD=https://launchpad.net/no-such-path
verdict "control: from a wrong Launchpad address the install fails, naming no source that served it (exit $status)" \
  "$([[ $status == 1 ]] && grep -q 'no source served it' "$work/wrong-address.err" && echo true || echo false)"

while read -r name digest; do
  [[ -z $name || $name == '#'* ]] || break
done < "$here/packages.txt"
[[ ${digest: -1} == 0 ]] && last=1 || last=0
printf '%s %s%s\n' "$name" "${digest%?}" "$last" > "$work/wrong-pin.txt"
install wrong-pin "$work/wrong-pin" INSTALL_ZSH_PINS="$work/wrong-pin.txt"
verdict "control: under a wrong pin the install fails on the bytes Launchpad served (exit $status)" \
  "$([[ $status == 1 ]] && grep -q '^::error::install-zsh: [^ ]*: https://launchpad\.net/[^ ]* served sha256 [0-9a-f]\{64\}, not the pinned [0-9a-f]\{64\}$' "$work/wrong-pin.err" && echo true || echo false)"

((failed == 0)) || exit 1
cat -- "$work/served.out"
