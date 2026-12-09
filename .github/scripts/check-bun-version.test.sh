#!/usr/bin/env bash
# Tests that check-bun-version.sh refuses a workflow that GitHub cannot read as YAML.
# Each case runs the real checker in a miniature repository.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-bun-version.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: a tree that passes — the pin, the wrapper action, one workflow using it, and
# a Dockerfile whose Bun tag comes from the ARG. Echoes the fixture root.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/actions/setup-bun"
  ln -s "$check_script" "$root/.github/scripts/check-bun-version.sh"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
  echo "1.3.14" > "$root/.bun-version"
  cat > "$root/.github/actions/setup-bun/action.yml" <<'YAML'
name: Setup Bun
description: Install the Bun version .bun-version locks.
runs:
  using: composite
  steps:
    - uses: oven-sh/setup-bun@v2
      with:
        bun-version-file: .bun-version
    - name: Check the installed Bun is the pinned binary
      shell: bash
      run: |
        bun=$(command -v bun)
        ci_tools_verify bun-linux-x64 "$bun" github-release
YAML
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [push]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v5
      - uses: ./.github/actions/setup-bun
      - run: bun install --frozen-lockfile
YAML
  cat > "$root/Dockerfile" <<'YAML'
ARG BUN_VERSION=1.3.14
FROM oven/bun:${BUN_VERSION} AS web
RUN bun install
YAML
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-bun-version.sh" 2>&1)
  status=$?
  set -e
}

echo "case: rule 2 — a file that is not YAML"
root=$(fixture bad-yaml)
printf 'jobs: [\n' > "$root/.github/workflows/broken.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, without a traceback" "$(contains "$out" 'broken.yaml is not valid YAML')"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

summary "check-bun-version.sh"
