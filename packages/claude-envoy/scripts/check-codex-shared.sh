#!/usr/bin/env bash
# Run one real-Codex case on the pinned builds. A missing prerequisite is UNKNOWN (2).
set -euo pipefail

usage() {
  echo 'Usage: check-codex-shared.sh {listed|terminals|delivered|isolated|ended|resumed|single-mcp|concurrent-start|first-prompt|ephemeral-first|stopped|own-process} [--no-trust] [--plugin-ref COMMIT]'
}

die() {
  echo "UNKNOWN: $*" >&2
  exit 2
}

case ${1:-} in
  -h|--help) usage; exit 0 ;;
  listed|terminals|delivered|isolated|ended|resumed|single-mcp|concurrent-start|first-prompt|ephemeral-first|stopped|own-process) case_name=$1; shift ;;
  *) usage >&2; exit 2 ;;
esac

no_trust=0
plugin_ref=''
while (( $# )); do
  case $1 in
    --no-trust) no_trust=1; shift ;;
    --plugin-ref)
      (( $# >= 2 )) || die '--plugin-ref needs a commit'
      plugin_ref=$2
      shift 2
      ;;
    *) usage >&2; exit 2 ;;
  esac
done
if (( no_trust )) && [[ $case_name == terminals || $case_name == own-process ]]; then
  die '--no-trust applies to cases driven through the shared app-server control socket'
fi

[[ -n ${LEGION_TEST_PG_DSN:-} ]] || die 'set LEGION_TEST_PG_DSN to a test Postgres server'
# The shared fixture creates and drops its own database on this test server.
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
for tool in bun npm go git tar; do
  command -v "$tool" >/dev/null || die "$tool is missing from PATH"
done
if [[ $case_name == terminals || $case_name == own-process || $case_name == ended || $case_name == resumed ]]; then
  command -v tmux >/dev/null || die 'tmux is missing from PATH'
fi
[[ $(uname -sm) == 'Linux x86_64' ]] || die 'only the Linux x64 npm builds are pinned'

package_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
repo=$(cd -- "$package_root/../.." && pwd)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/codex-shared.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT

source=$package_root
if [[ -n $plugin_ref ]]; then
  commit=$(git -C "$repo" rev-parse --verify --end-of-options "$plugin_ref^{commit}") ||
    die "cannot resolve plugin commit $plugin_ref"
  mkdir "$scratch/source"
  git -C "$repo" archive "$commit" | tar -xf - -C "$scratch/source" ||
    die "cannot archive plugin commit $commit"
  if ! (cd "$scratch/source" && bun install --frozen-lockfile) >&2; then
    die "cannot install the dependencies of plugin commit $commit"
  fi
  source=$scratch/source/packages/claude-envoy
  printf 'Plugin source commit %s\n' "$commit"
fi

install_codex() {
  local version=$1 npm_pin native_pin prefix=$scratch/codex-$1 recorded binary
  case $version in
    0.164.0)
      npm_pin=sha512-TWj7UGyPRe3Pj/A3ddNAxs1te3a/W/xAd+J0LHrrFTmsSfahGMOLF/vn88D3QCIgAT3B1rm1y/Z3NYE0rx6cZQ==
      native_pin=sha512-XLAoaWsGOT2khzl+P4FYDPTkzAr9W0VFXFaVkqlFdkM0soa1gH/4S0wSD57Ek3HHwkirAEGz2/Mwehseh+l5Mg==
      ;;
    0.170.0)
      npm_pin=sha512-dwoughgqjiik++CFaNkjQ5y6pJO6LUzu5P1z8Hy4LUeJ+aIYcX/QO1P5rOQnHmBG4agOM7Y+hc4LtVo/a4GFiw==
      native_pin=sha512-6cCZJaZL17tiTAvhd1Pirt8vsV1dP8CfG94+IHygUO4m24oYLQrIInJJLyKzcMv/uUonbu1dF2JmcXhA/s5bsg==
      ;;
    0.171.0)
      npm_pin=sha512-1IOFzL2Xg86tLdw6kDo3GoKbkQENgQi7TI6rlEvN132R7ngSw7SNOIQoTcnKzSZZ8kf9N9GynCweSoaFbqk2Eg==
      native_pin=sha512-l66NZkQgdk2C3pbcfULDz42yEUB581MVA6I+Y43Wp4OIqEy73HCdmZ0GTjeAHY2ycuH4N00d9VsLrwT1jxshTw==
      ;;
    0.172.0)
      npm_pin=sha512-yHf/6wbw4Zvha2M2ylDhDrU9FgfKLYgV6xSzSjlz3gxQNsiVLkXo+fPGwBqvP0A5geLtZs9wAbq+1v7+ZVWJ0g==
      native_pin=sha512-YJq6Wz3PFXV5LZ0OQc3/o+gpM3pLmQ/8n8uM2zF/m0O/8zED+uSPT8Ln1KGRrqR8Q6eon9YdWlhueAunVTZ+eg==
      ;;
    0.173.0)
      npm_pin=sha512-DmeLXq5gNEktKqi4k3/VolB8oS5g36gtGbd5Oovuwj7wk5pRbtRb90KOvtUz4+2nZPh2GKC0apNxkVyYz/OD1A==
      native_pin=sha512-1iXZmfXdp3fWRIAeqrExaXVubw695SpJS/HEMM7dfwTVkUdbGK1fVLkQIFT68HNwOAUkHZpvjEDargiRzNfBAg==
      ;;
    0.154.0)
      npm_pin=sha512-FV/x1OHXYv/ifjf3mXj9ThTTAWcUZN6cGIRQRhRxkKNOPuImu1WW0c8ev1vUkE9XGH90dEnYG1tBjIkxRikg0w==
      native_pin=sha512-a4FI3A8sGtwGrOqltrPbrS2hajrHQG591EwmRfiRoLMb10VxdBtUGW4gu6IJVYENiYGA7k3P4jlRHEoCZU/s9Q==
      ;;
    *) die "Codex $version has no integrity pin" ;;
  esac

  if ! npm install --prefix "$prefix" --registry https://registry.npmjs.org \
    --no-save --no-audit --no-fund --ignore-scripts --loglevel=error --fetch-retries=0 \
    "@openai/codex@$version" >"$scratch/npm-$version.log" 2>&1; then
    cat "$scratch/npm-$version.log" >&2
    die "npm did not install Codex $version"
  fi
  recorded=$(bun -e '
    const packages = (await Bun.file(process.argv[1]).json()).packages ?? {};
    console.log(packages["node_modules/@openai/codex"]?.integrity,
      packages["node_modules/@openai/codex-linux-x64"]?.integrity);
  ' "$prefix/node_modules/.package-lock.json") || die "npm recorded no integrity for Codex $version"
  [[ $recorded == "$npm_pin $native_pin" ]] || die "Codex $version does not match its npm integrity pins"

  local installed=("$prefix"/node_modules/@openai/codex-linux-x64/vendor/*/bin/codex)
  binary=${installed[0]}
  [[ -x $binary ]] || die "npm left no Codex $version binary"
  local printed
  printed=$("$binary" --version 2>/dev/null) || die "the Codex $version binary does not print its version"
  [[ $printed == "codex-cli $version" ]] || die "Codex $version printed '$printed'"
  printf '%s\n' "$binary"
}

old_binary=''
versions=(0.164.0 0.170.0 0.171.0 0.172.0 0.173.0)
if [[ $case_name == own-process ]]; then
  old_binary=$(install_codex 0.154.0)
elif [[ $case_name == single-mcp || $case_name == concurrent-start ]]; then
  versions=(0.172.0 0.173.0)
fi

# Run the case's test $2 on $binary, writing its output to the log file $1.
run_case() {
  (
    cd "$package_root"
    LEGION_TEST_CODEX_SHARED_CASE=$2 \
    LEGION_TEST_CODEX_SHARED_BINARY=$binary \
    LEGION_TEST_CODEX_SHARED_OLD_BINARY=$old_binary \
    LEGION_TEST_CODEX_SHARED_SOURCE=$source \
    LEGION_TEST_CODEX_SHARED_NO_TRUST=$no_trust \
      bun test --timeout=480000 --preload @legion/test-fixtures/row-deadline \
        tests/codex-shared-real.test.ts \
        --test-name-pattern " $2$"
  ) >"$1" 2>&1
}

# Run the case's test $2 into the log file $1, set $result to its exit status, and print the log.
run_shown() {
  result=0
  run_case "$1" "$2" || result=$?
  sed "s/^/Codex $version | /" "$1"
}

# Judge the log $1 of a run that exited $2, setting $outcome to UNKNOWN, completed or FAIL.
judge() {
  if grep -qE 'CODEX_SHARED_SETUP_FAILED|CODEX_SHARED_STOP_HANG|CODEX_SHARED_ORDER_UNKNOWN|^[[:space:]]*[1-9][0-9]* skip' "$1"; then
    outcome=UNKNOWN
  elif (( $2 == 0 )) && grep -qE '^[[:space:]]*1 pass[[:space:]]*$' "$1" && \
    grep -qE '^[[:space:]]*0 fail[[:space:]]*$' "$1"; then
    outcome=completed
  else
    outcome=FAIL
  fi
}

# Run order $1 of the `stopped` case on Codex $version and judge it, setting $outcome.
# after-owner starts B once A's first turn has ended and its owner entry is published;
# together starts B before A's first prompt and gives both first prompts at once.
# A run that fails on Codex's own daemon stop hang, or that cannot confirm its order, runs once
# more, and only the last run is judged.
run_stopped_order() {
  local order=$1 test_name=stopped log=$scratch/$version-$1.log result=0 why=''
  if [[ $order == together ]]; then test_name=stopped-together; fi
  run_shown "$log" "$test_name"
  if (( result != 0 )); then
    # A shared app server still running ten seconds after `daemon stop` is Codex's own hang.
    if grep -q CODEX_SHARED_STOP_HANG "$log"; then
      why="Codex's own daemon stop hung"
    elif grep -q CODEX_SHARED_ORDER_UNKNOWN "$log"; then
      why='the run did not confirm its order'
    fi
  fi
  if [[ -n $why ]]; then
    echo "UNKNOWN Codex $version $order run 1: $why; running once more"
    log=$scratch/$version-$order-2.log
    run_shown "$log" "$test_name"
  fi
  judge "$log" "$result"
  if [[ $outcome == completed ]]; then
    echo "Codex $version completed stopped ($order)"
  else
    echo "$outcome Codex $version stopped ($order)"
  fi
}

verdict=0
for version in "${versions[@]}"; do
  if ! binary=$(install_codex "$version"); then
    echo "UNKNOWN Codex $version $case_name"
    if (( verdict == 0 )); then verdict=2; fi
    continue
  fi
  if [[ $case_name == stopped ]]; then
    # Both orders run on every version: the version fails if either order fails, else it is
    # UNKNOWN if either order is UNKNOWN.
    version_outcome=completed
    for order in after-owner together; do
      run_stopped_order "$order"
      if [[ $outcome == FAIL ]]; then
        version_outcome=FAIL
      elif [[ $outcome == UNKNOWN && $version_outcome == completed ]]; then
        version_outcome=UNKNOWN
      fi
    done
    outcome=$version_outcome
  else
    log=$scratch/$version.log
    run_shown "$log" "$case_name"
    judge "$log" "$result"
  fi
  if [[ $outcome == UNKNOWN ]]; then
    echo "UNKNOWN Codex $version $case_name"
    if (( verdict == 0 )); then verdict=2; fi
  elif [[ $outcome == completed ]]; then
    echo "Codex $version completed $case_name"
  else
    echo "FAIL Codex $version $case_name"
    verdict=1
  fi
done
if (( verdict == 0 )); then
  echo "PASS $case_name on Codex ${versions[*]}${old_binary:+ and 0.154.0 (interactive)}"
fi
exit "$verdict"
