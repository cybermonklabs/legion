#!/usr/bin/env bash
# Tests for `check-ci-tools.sh`, its rule 2 over the Quint bundle's release pairing, and for the
# model tools installer (.github/actions/install-model-tools/install.sh) before it fetches anything.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script into its .github/scripts/, so the code under test is the code CI runs, not a copy that
# can drift: the script resolves its root from its own path (`cd "$(dirname "$0")/../.."`), which
# the symlink puts at the fixture root.
# A fixture holds the whole green tree — the manifest, the two pins the rows agree with, a
# workflow and an action — and a red case changes one thing in it.
#
# NO CASE REACHES THE NETWORK. The check under test reads the tree alone and has no mode that
# reads the package, because .github/scripts/mirror-ci-tools.sh reads the package on every run of
# image-publish.yaml's ci-images job and is the only judge of a copy's state.
#
# No case runs the gate over this repository's own tree: the Bazel test
# //.github/scripts:check_ci_tools does, on every change, so a case here would only reach that
# same verdict a second time in the same CI run.
#
# Run from anywhere: .github/scripts/check-ci-tools.test.sh
# CI runs it as the Bazel test //.github/scripts:check_ci_tools_test.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-ci-tools.sh"
repo_paths_script="$script_dir/repo-paths.sh"
model_tools=.github/actions/install-model-tools
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The digests the fixtures use. Made up: nothing fetches them, and what each case reads is the
# row and the pin they match.
TOOL=0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
QUINT_AARCH64=1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
JJ=2c3d4e5f607182932c3d4e5f607182932c3d4e5f607182932c3d4e5f60718293
JJ_ARCHIVE=8293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f9
BUN=3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
SOLO=5f60718293a4b5c65f60718293a4b5c65f60718293a4b5c65f60718293a4b5c6
UV=4e5f60718293a4b54e5f60718293a4b54e5f60718293a4b54e5f60718293a4b5
UV_ARCHIVE=60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
PLUGIN=718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8
REGISTRY=ghcr.io/example/fixture/ci
TOOL_URL=https://github.com/example/tool/releases/download/v1.0.0/tool_1.0.0_linux_amd64.tar.gz
JJ_URL=https://github.com/example/jj/releases/download/v5.5.5/jj-v5.5.5-x86_64.tar.gz
UV_URL=https://github.com/example/uv/releases/download/6.6.6/uv-x86_64-unknown-linux-gnu.tar.gz
UV_WHEEL=https://files.pythonhosted.org/packages/py3/u/uv/uv-6.6.6-py3-none-any.whl
PLUGIN_URL=https://github.com/example/pulumi-docker/releases/download/v4.4.4/pulumi-resource-docker-v4.4.4-linux-amd64.tar.gz
PLUGIN_VENDOR=https://get.pulumi.com/releases/plugins/pulumi-resource-docker-v4.4.4-linux-amd64.tar.gz

# pins <root> [bun] [ARG JJ_TOOL] [ARG UV_VERSION] [ARG UV_SHA256] [DockerPluginVersion]
#   [ARG BAZELISK_VERSION] [ARG BAZELISK_SHA256] [ARG BAZEL_VERSION] [ARG BAZEL_SHA256]
#   [ARG JJ_SHA256]: writes the pins the rows answer to.
#   The four Bazel ARGs default to the version and digest of the fixture's self-pinned row, so a
#   fixture that names that row bazelisk or bazel agrees with them. ARG JJ_SHA256 is written only
#   where one is given, as the gate reads it only where the Dockerfile declares it.
pins() {
  local root=$1 bun=${2:-9.9.9} jj_tool=${3:-github:example/jj@5.5.5} uv_version=${4:-6.6.6} \
    uv_sha256=${5:-$UV_ARCHIVE} docker_plugin=${6:-4.4.4} bazelisk_version=${7:-1.0.0} \
    bazelisk_sha256=${8:-$TOOL} bazel_version=${9:-1.0.0} bazel_sha256=${10:-$TOOL} \
    jj_sha256=${11:-} jj_sha256_line=
  [ -z "$jj_sha256" ] || jj_sha256_line="ARG JJ_SHA256=$jj_sha256"
  printf '%s\n' "$bun" > "$root/.bun-version"
  cat > "$root/packages/daemon/docker/worker.Dockerfile" <<DOCKERFILE
# syntax=docker/dockerfile:1
ARG JJ_TOOL=$jj_tool
$jj_sha256_line
ARG UV_VERSION=$uv_version
ARG UV_SHA256=$uv_sha256
ARG BAZELISK_VERSION=$bazelisk_version
ARG BAZELISK_SHA256=$bazelisk_sha256
ARG BAZEL_VERSION=$bazel_version
ARG BAZEL_SHA256=$bazel_sha256
FROM scratch
DOCKERFILE
  cat > "$root/packages/envoy/infra/internal/pulumitest/pulumitest.go" <<GO
package pulumitest

// DockerPluginVersion is the plugin version the live programs pin.
const DockerPluginVersion = "$docker_plugin"
GO
}

# fixture <name> [self-pinned row name]: a green tree with five rows, the pins they agree with,
# and a workflow and an action that fetch a tool through the helper and name no URL
# of their own. Echoes the fixture root. Each case names its own tree: two cases sharing a name
# would share a tree, so a repeated name is refused here rather than surfacing as the `ln -s`
# below failing.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/actions/install-tool" \
    "$root/packages/daemon/docker" "$root/packages/envoy/infra/internal/pulumitest"
  ln -s "$check_script" "$root/.github/scripts/check-ci-tools.sh"
  # The gate reads this repository's own name out of what repo-paths.sh answers, and stops with
  # no verdict at all when it cannot run it, so the fixture holds the real script beside the
  # gate. The name every fixture is judged against is the one that script defaults to,
  # cybermonklabs/legion, because the gate takes GITHUB_REPOSITORY out of its environment.
  ln -s "$repo_paths_script" "$root/.github/scripts/repo-paths.sh"
  pins "$root"
  cat > "$root/.github/ci-tools.yaml" <<YAML
registry: $REGISTRY

tools:
  - name: ${2:-tool}
    version: 1.0.0
    digest: $TOOL
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: $TOOL_URL
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: $TOOL_URL
    mirror_member: ""

  - name: jj
    version: 5.5.5
    digest: $JJ
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: $JJ_URL
    primary_digest: $JJ_ARCHIVE
    primary_digest_of: the release tarball, whole
    primary_member: ./jj
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: $JJ_URL
    mirror_member: ./jj

  - name: bun-linux-x64
    version: 9.9.9
    digest: $BUN
    digest_of: the installed bun binary
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 60
    npm_package: "@oven/bun-linux-x64"
    npm_member: package/bin/bun

  - name: uv
    version: 6.6.6
    digest: $UV
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: $UV_URL
    primary_digest: $UV_ARCHIVE
    primary_digest_of: the release tarball, whole
    primary_member: uv-x86_64-unknown-linux-gnu/uv
    second_source: pypi
    max_time: 60
    second_url: $UV_WHEEL
    second_member: uv-6.6.6.data/scripts/uv

  - name: pulumi-docker
    version: 4.4.4
    digest: $PLUGIN
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: $PLUGIN_URL
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: pulumi-releases
    max_time: 60
    second_url: $PLUGIN_VENDOR
    second_member: ""
YAML
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [push]
jobs:
  lint:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/install-tool
YAML
  cat > "$root/.github/actions/install-tool/action.yml" <<'YAML'
name: Install tool
description: Installs the tool through the one helper, so it names no URL of its own.
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        . "$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh"
        ci_tools_fetch tool "$RUNNER_TEMP/tool.tar.gz"
YAML
  echo "$root"
}

# run_gate <root>: the check under test against that tree. Sets `out` to the combined output and
# `status` to the exit code. Not a subshell, so both survive the call.
run_gate() {
  set +e
  out=$("$1/.github/scripts/check-ci-tools.sh" 2>&1)
  status=$?
  set -e
}

quint_row() {
  local root=$1 name=$2 version=$3 digest=$4
  local url="https://github.com/example/models/releases/download/v$version/$name-$version.tar.gz"
  cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: $name
    version: $version
    digest: $digest
    digest_of: the release asset, whole
    primary_source: github-release
    primary: $url
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: $url
    mirror_member: ""
YAML
}

quint_fixture() {
  local root file
  root=$(fixture "$1")
  for file in ci-tools.sh ci-log-guard.sh ci-log-command.sh ci-log-command ci_log_command.py; do
    ln -s "$script_dir/$file" "$root/.github/scripts/$file"
  done
  quint_row "$root" quint "${5-0.35.0}" "$TOOL"
  printf '    pairing_read_from: 0.35.0\n    evaluator_version: 0.8.0\n    apalache_version: %s\n' "${4-0.62.4}" >> "$root/.github/ci-tools.yaml"
  quint_row "$root" quint-aarch64 "${2:-0.35.0}" "$QUINT_AARCH64"
  printf '    pairing_read_from: 0.35.0\n    evaluator_version: 0.8.0\n    apalache_version: 0.62.4\n' >> "$root/.github/ci-tools.yaml"
  quint_row "$root" quint-evaluator "${3:-0.8.0}" "$JJ"
  quint_row "$root" quint-evaluator-aarch64 0.8.0 "$BUN"
  quint_row "$root" apalache 0.62.4 "$SOLO"
  printf '%s\n' "$root"
}

echo "case: rule 2 — the Quint bundle agrees with the release pairing"
root=$(quint_fixture pin-quint-agrees)
run_gate "$root"
check "passes with the matching Quint bundle" "$(is "$status" 0)"

echo "case: rule 2 — the Quint version disagrees with the release pairing"
root=$(quint_fixture pin-quint-alone 999.0.0 0.8.0 0.62.4 999.0.0)
run_gate "$root"
check "refuses the Quint version change with both architectures at the same release" "$(is "$status" 1)"
check "names the Quint row and the pairing field" \
  "$(contains "$out" "the quint row's version is '999\\.0\\.0', but its pairing_read_from pins 0\\.35\\.0")"

echo "case: rule 2 — a newline in the base Quint version"
root=$(quint_fixture pin-quint-newline 0.35.0 0.8.0 0.62.4 '"0.35.0\n0.36.0"')
run_gate "$root"
check "refuses the malformed Quint version" "$(is "$status" 1)"
check "prints the release version diagnostic" \
  "$(contains "$out" "the quint row's version must be a release version")"
check "reports the gate's refusal instead of a traceback" \
  "$(contains "$out" '^::error::[0-9][0-9]* problem(s) between \.github/ci-tools\.yaml and the tools CI installs$')"

echo "case: rule 2 — the Quint arm64 version disagrees with the base row"
root=$(quint_fixture pin-quint-version 999.0.0)
run_gate "$root"
check "refuses the Quint version change" "$(is "$status" 1)"
check "names the mismatched Quint versions" \
  "$(grep -Fq -- "the quint-aarch64 row's version is '999.0.0', but the quint row pins 0.35.0" <<<"$out" && echo true || echo false)"

echo "case: rule 2 — the evaluator version disagrees with Quint's release pairing"
root=$(quint_fixture pin-evaluator-version 0.35.0 999.0.0)
run_gate "$root"
check "refuses the evaluator version change" "$(is "$status" 1)"
check "names the evaluator row and pin field" \
  "$(grep -Fq -- "the quint-evaluator row's version is '999.0.0', but the quint row's evaluator_version pins 0.8.0" <<<"$out" && echo true || echo false)"

echo "case: rule 2 — a Quint row lacks a pairing field"
root=$(quint_fixture pin-apalache-missing 0.35.0 0.8.0 '""')
run_gate "$root"
check "refuses the empty pin" "$(is "$status" 1)"
check "names the Apalache pin field" \
  "$(contains "$out" "the quint row's apalache_version must be a release version")"

# The python3 the installer cases put on a PATH of their own: the interpreter python3 reports as
# sys.executable, not the first python3 on the caller's PATH, which can be a version manager's
# shim (mise's) that refuses to run from a PATH that holds no mise.
python=$(python3 -I -c 'import sys; print(sys.executable)')
[[ $python == /* && -x $python ]] || {
  echo "python3 did not report an absolute executable path: $python" >&2
  exit 1
}

# installer_fixture <name> <uname -s result>: a minimal tree that must never try to fetch.
installer_fixture() {
  local root="$work/$1"
  mkdir -p "$root/bin" "$root/$model_tools" "$root/.github/scripts"
  ln -s "$script_dir/../../$model_tools/install.sh" "$root/$model_tools/install.sh"
  printf '%s\n' 'echo "sourced ci-tools.sh too early" >&2' 'return 99' > "$root/.github/scripts/ci-tools.sh"
  printf '%s\n' '#!/bin/sh' "[ \"\$#\" = 1 ] && [ \"\$1\" = -s ] || exit 99" \
    "printf '%s\\n' '$2'" > "$root/bin/uname"
  chmod +x "$root/bin/uname"
  printf '%s\n' "$root"
}

echo "case: the model tools installer refuses when curl and sha256sum are missing"
root=$(installer_fixture missing-prerequisites Linux)
ln -s "$python" "$root/bin/python3"
ln -s "$(command -v tar)" "$root/bin/tar"
status=0
out=$(PATH="$root/bin" "$BASH" "$root/$model_tools/install.sh" "$root/not-installed" 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "prints only the missing curl and sha256sum diagnostic" \
  "$(is "$out" 'install-model-tools: missing prerequisites: curl sha256sum')"
check "does not create an installation directory" "$(is "$([[ -e $root/not-installed ]] && echo yes || echo no)" no)"

echo "case: the model tools installer refuses a non-Linux host"
root=$(installer_fixture non-linux Darwin)
status=0
out=$(PATH="$root/bin" "$BASH" "$root/$model_tools/install.sh" "$root/not-installed" 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "prints only the Linux requirement" "$(is "$out" 'install-model-tools: Linux is required')"
check "does not create an installation directory" "$(is "$([[ -e $root/not-installed ]] && echo yes || echo no)" no)"

# Use the real pairing helper, but fail without reaching the network if the
# installer attempts a fetch.
quint_installer_fixture() {
  local root
  root=$(quint_fixture "$@")
  mkdir -p "$root/bin" "$root/$model_tools"
  ln -s "$script_dir/../../$model_tools/install.sh" "$root/$model_tools/install.sh"
  printf '%s\n' '#!/bin/sh' 'echo "unexpected curl" >&2' 'exit 99' > "$root/bin/curl"
  chmod +x "$root/bin/curl"
  printf '%s\n' "$root"
}

run_installer() {
  status=0
  out=$(PATH="$1/bin:$PATH" "$BASH" "$1/$model_tools/install.sh" "$1/tools" 2>"$1/stderr") || status=$?
  err=$(<"$1/stderr")
}

echo "case: the model tools installer refuses a mismatched Quint release pairing"
root=$(quint_installer_fixture installer-pairing-mismatch 0.35.0 999.0.0)
run_installer "$root"
check "exits 1" "$(is "$status" 1)"
check "keeps stdout empty on refusal" "$(is "$out" '')"
check "names the evaluator mismatch on stderr" \
  "$(contains "$err" "the quint-evaluator row's version is '999\\.0\\.0', but the quint row's evaluator_version pins 0\\.8\\.0")"
check "refuses before creating a tools directory" "$(is "$([[ -e $root/tools ]] && echo yes || echo no)" no)"

echo "case: the model tools installer prints a failed pairing check's stderr"
root=$(quint_installer_fixture installer-pairing-read-error)
rm -- "$root/.github/ci-tools.yaml"
run_installer "$root"
check "exits 1" "$(is "$status" 1)"
check "names the failed pairing check" "$(contains "$err" 'cannot check the Quint release pairing')"
check "prints the helper's diagnostic on stderr" "$(contains "$err" 'No such file or directory')"

echo "case: the model tools installer ignores stderr from a successful pairing check"
root=$(quint_installer_fixture installer-pairing-warning)
{
  printf '%s\n' '#!/usr/bin/env bash' "python=$(printf '%q' "$python")" \
    "warned=$(printf '%q' "$root/warned")"
  cat <<'BASH'
if [[ $# == 3 && $1 == -B && $2 == - && $3 == "$CI_TOOLS_MANIFEST" ]]; then
  echo 'pairing warning' >&2
  : > "$warned"
fi
exec "$python" "$@"
BASH
} > "$root/bin/python3"
chmod +x "$root/bin/python3"
quint_install="$root/tools/quint-0.35.0"
evaluator_install="$root/tools/quint-home/rust-evaluator-v0.8.0"
mkdir -p "$quint_install" "$evaluator_install"
touch "$quint_install/quint" "$evaluator_install/quint_evaluator"
chmod +x "$quint_install/quint" "$evaluator_install/quint_evaluator"
printf '%s\n' "$TOOL" > "$quint_install/.ci-tools-quint"
printf '%s\n' "$QUINT_AARCH64" > "$quint_install/.ci-tools-quint-aarch64"
printf '%s\n' "$JJ" > "$evaluator_install/.ci-tools-quint-evaluator"
printf '%s\n' "$BUN" > "$evaluator_install/.ci-tools-quint-evaluator-aarch64"
run_installer "$root"
check "exits 0" "$(is "$status" 0)"
check "prints pinned Quint settings on stdout" "$(contains "$out" '^QUINT_VERSION=0\.35\.0$')"
check "the pairing helper emitted the warning" "$(is "$([[ -f $root/warned ]] && echo yes || echo no)" yes)"
check "does not print the pairing warning on stderr" "$(is "$([[ $err == *'pairing warning'* ]] && echo yes || echo no)" no)"

summary "check-ci-tools.sh"
