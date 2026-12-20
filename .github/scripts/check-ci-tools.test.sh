#!/usr/bin/env bash
# Tests for `check-ci-tools.sh`: the Quint release pairing, GitHub release-asset URL semantics,
# and the model tools installer before it fetches anything.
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
# //.github/scripts:check_ci_tools does, on every change to a file it reads, so a case here would
# only reach that same verdict a second time in the same CI run.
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
WATCHMAN=93a4b5c6d7e8f90a93a4b5c6d7e8f90a93a4b5c6d7e8f90a93a4b5c6d7e8f90a
WATCHMAN_ARCHIVE=a4b5c6d7e8f90a1ba4b5c6d7e8f90a1ba4b5c6d7e8f90a1ba4b5c6d7e8f90a1b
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
  ln -s "$script_dir/ci_log_command.py" "$root/.github/scripts/ci_log_command.py"
  ln -s "$script_dir/ci-log-command" "$root/.github/scripts/ci-log-command"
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

echo "case: ar-remote is not a manifest source"
root=$(fixture shape-ar-remote)
cat >> "$root/.github/ci-tools.yaml" <<YAML

  - name: remote
    version: 1.0.0
    digest: $BUN
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ar-remote
    max_time: 60
YAML
run_gate "$root"
check "refuses ar-remote as a row source" "$(is "$status" 1)"
check "names the rejected source" \
  "$(contains "$out" "the remote row's second_source is ar-remote")"

# watchman_row <root> [version] [primary_digest]: appends a watchman row in the shape of the
# manifest's, its digest of the binary inside the release zip and its primary_digest of the zip.
# watchman_pins <root> [ARG WATCHMAN_TOOL] [ARG WATCHMAN_SHA256]: appends the two ARGs that row
# answers to, a value of "-" leaving that ARG out. The green fixture writes neither, which is the
# tree in which the gate reads neither ARG.
watchman_row() {
  local version=${2:-7.7.7}
  local url="https://github.com/example/watchman/releases/download/v$version/watchman-v$version-linux.zip"
  cat >> "$1/.github/ci-tools.yaml" <<YAML

  - name: watchman
    version: $version
    digest: $WATCHMAN
    digest_of: the binary inside the release zip
    primary_source: github-release
    primary: $url
    primary_digest: ${3:-$WATCHMAN_ARCHIVE}
    primary_digest_of: the release zip, whole
    primary_member: watchman-v$version-linux/bin/watchman
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: $url
    mirror_member: watchman-v$version-linux/bin/watchman
YAML
}
watchman_pins() {
  local tool=${2:-github:example/watchman@7.7.7} sha256=${3:-$WATCHMAN_ARCHIVE}
  [ "$tool" = - ] || printf 'ARG WATCHMAN_TOOL=%s\n' "$tool" >> "$1/packages/daemon/docker/worker.Dockerfile"
  [ "$sha256" = - ] || printf 'ARG WATCHMAN_SHA256=%s\n' "$sha256" >> "$1/packages/daemon/docker/worker.Dockerfile"
}

echo "case: rule 2 — the watchman row agrees with ARG WATCHMAN_TOOL and ARG WATCHMAN_SHA256"
root=$(fixture pin-watchman-agrees)
watchman_row "$root"
watchman_pins "$root"
run_gate "$root"
check "exits 0" "$(is "$status" 0)"
check "and counts the watchman row with the rest" \
  "$(contains "$out" '^.github/ci-tools.yaml holds 6 row(s), each agreeing with the pin that installs it')"

echo "case: rule 2 — the watchman row and ARG WATCHMAN_TOOL disagree"
root=$(fixture pin-watchman-version)
watchman_row "$root"
watchman_pins "$root" github:example/watchman@7.7.8
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both values and both files" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the watchman row's version is 7.7.7 and packages/daemon/docker/worker.Dockerfile pins ARG WATCHMAN_TOOL=github:example/watchman@7.7.8, whose version is 7.7.8.")"
check "and says which to move" "$(contains "$out" "move this row and the watchman-aarch64 row to the ARG's version, or the ARG to the row's.$")"

echo "case: rule 2 — the watchman row's primary_digest and ARG WATCHMAN_SHA256 disagree"
# The row's own `digest` is of the binary inside the zip, so the literal that answers to the ARG
# is `primary_digest`: both are the digest of the release zip the binary comes out of.
root=$(fixture pin-watchman-digest)
watchman_row "$root"
watchman_pins "$root" github:example/watchman@7.7.7 "$WATCHMAN"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both digests and both files" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the watchman row's primary_digest is $WATCHMAN_ARCHIVE and packages/daemon/docker/worker.Dockerfile pins ARG WATCHMAN_SHA256=$WATCHMAN.")"
check "and says one admits what the other refuses" \
  "$(contains "$out" 'one of the two admits bytes the other refuses')"

echo "case: rule 2 — a watchman row and a Dockerfile that declares no ARG WATCHMAN_SHA256"
# Without this refusal, deleting the ARG would leave the row its own pin, and the image and the
# tests would install two zips the gate no longer compares.
root=$(fixture pin-watchman-sha256-missing)
watchman_row "$root"
watchman_pins "$root" github:example/watchman@7.7.7 -
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the ARG it lacks and the row that answers to it" \
  "$(contains "$out" "^packages/daemon/docker/worker.Dockerfile:1: this file declares no ARG WATCHMAN_SHA256=<value>, and the watchman row of .github/ci-tools.yaml carries what it pins$")"

echo "case: rule 2 — a watchman row and a Dockerfile that declares no ARG WATCHMAN_TOOL"
root=$(fixture pin-watchman-tool-missing)
watchman_row "$root"
watchman_pins "$root" -
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the ARG it lacks and the row that answers to it" \
  "$(contains "$out" "^packages/daemon/docker/worker.Dockerfile:1: this file declares no ARG WATCHMAN_TOOL=<value>, and the watchman row of .github/ci-tools.yaml carries what it pins$")"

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
  for file in ci-tools.sh ci-log-guard.sh ci-log-command.sh; do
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

echo "case: rule 2 — a .bazelversion and no bazel row"
root=$(fixture pin-bazel-no-row)
printf '1.0.0\n' > "$root/.bazelversion"
run_gate "$root"
check "fails" "$(is "$status" 1)"

echo "case: rule 3 — release-asset addresses the gate's one spelling misses"
# GitHub serves one release asset at more than one address, and this rule compares text against
# one of them. All three below were measured against github.com on 2026-11-09:
# /releases/latest/download/<asset> answered 302 to the tagged asset, and the http:// and the
# www.github.com spellings each answered 301 to it. None of the three is an address a job
# assembles from pieces, and none is in a file whose name holds .test., so none is one of the two
# bounds this gate's header names: each is a release asset a new install fetches with no row, no
# entry and nothing saying so, which is the class rule 3 closes.
root=$(fixture reach-asset-spellings)
cat > "$root/.github/workflows/spellings.yaml" <<'YAML'
name: Spellings
on: [push]
jobs:
  spellings:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com/other/thing/releases/latest/download/thing.tar.gz
          curl -fsSL -O http://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://www.github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the latest-release permalink" \
  "$(contains "$out" '^.github/workflows/spellings.yaml:9: this file fetches a release asset of other/thing at https://github.com/other/thing/releases/latest/download/thing.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the http:// spelling of a tagged asset" \
  "$(contains "$out" '^.github/workflows/spellings.yaml:10: this file fetches a release asset of other/thing at http://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the www.github.com spelling of a tagged asset" \
  "$(contains "$out" '^.github/workflows/spellings.yaml:11: this file fetches a release asset of other/thing at https://www.github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — the host is case-insensitive and the path is not"
# A URL's host is not case-sensitive and github.com's release path is, measured against
# github.com on 2026-11-09: https://GitHub.com/<o>/<r>/releases/download/<tag>/<asset> answered
# 302 with the asset, and so did https://GITHUB.COM/<o>/<r>/releases/latest/download/<asset>,
# while /RELEASES/download/ and /releases/DOWNLOAD/ each answered 404. So the two spellings that
# serve the asset are refused and the one that serves nothing is not: a rule that reads the whole
# address without regard to case would refuse an address github.com does not answer, which is a
# false refusal of its own. The count assertion is what holds those two apart.
root=$(fixture reach-host-case)
cat > "$root/.github/workflows/host-case.yaml" <<'YAML'
name: Host case
on: [push]
jobs:
  host-case:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://GitHub.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://GITHUB.COM/other/thing/releases/latest/download/thing.tar.gz
          curl -fsSL -O https://github.com/other/thing/RELEASES/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the mixed-case host" \
  "$(contains "$out" '^.github/workflows/host-case.yaml:9: this file fetches a release asset of other/thing at https://GitHub.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the upper-case host on the latest permalink" \
  "$(contains "$out" '^.github/workflows/host-case.yaml:10: this file fetches a release asset of other/thing at https://GITHUB.COM/other/thing/releases/latest/download/thing.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "and refuses those two alone, leaving the upper-case path github.com answers 404 for" \
  "$(contains "$out" '^::error::2 problem(s) between .github/ci-tools.yaml and the tools CI installs$')"

echo "case: rule 3 — the host written with a trailing dot and with an explicit port"
# Two more spellings of the same host, measured against github.com on 2026-11-09:
# https://github.com./<o>/<r>/releases/download/… answered 301 to the canonical form,
# https://github.com:443/… answered 302 with the asset, and http://github.com:80/… answered 301.
# A host is the same host written these ways, so the rule reads all three.
root=$(fixture reach-host-dot-port)
cat > "$root/.github/workflows/host-forms.yaml" <<'YAML'
name: Host forms
on: [push]
jobs:
  host-forms:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com./other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://github.com:443/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O http://github.com:80/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the trailing-dot host" \
  "$(contains "$out" '^.github/workflows/host-forms.yaml:9: this file fetches a release asset of other/thing at https://github.com./other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the host with an explicit 443" \
  "$(contains "$out" '^.github/workflows/host-forms.yaml:10: this file fetches a release asset of other/thing at https://github.com:443/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "and names the http host with an explicit 80" \
  "$(contains "$out" '^.github/workflows/host-forms.yaml:11: this file fetches a release asset of other/thing at http://github.com:80/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — a bare host, an upper-case scheme, userinfo, and a bare API host"
# curl and wget supply a bare host's scheme, and GitHub ignores userinfo.
# These spellings must identify the same release asset as the canonical URL.
root=$(fixture reach-scheme-and-userinfo)
cat > "$root/.github/workflows/spellings-more.yaml" <<'YAML'
name: More spellings
on: [push]
jobs:
  more:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O HTTPS://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://user@github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O api.github.com/repos/other/thing/releases/assets/183937293
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the address written with no scheme at all" \
  "$(contains "$out" '^.github/workflows/spellings-more.yaml:9: this file fetches a release asset of other/thing at github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the upper-case scheme" \
  "$(contains "$out" '^.github/workflows/spellings-more.yaml:10: this file fetches a release asset of other/thing at HTTPS://github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the address that carries userinfo" \
  "$(contains "$out" '^.github/workflows/spellings-more.yaml:11: this file fetches a release asset of other/thing at https://user@github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz, and no row of .github/ci-tools.yaml names that URL')"
check "names the API endpoint written with no scheme" \
  "$(contains "$out" '^.github/workflows/spellings-more.yaml:12: this file fetches a release asset of other/thing at api.github.com/repos/other/thing/releases/assets/183937293, and no row of .github/ci-tools.yaml names that URL')"
check "and refuses those four and nothing else" \
  "$(contains "$out" '^::error::4 problem(s) between .github/ci-tools.yaml and the tools CI installs$')"

echo "case: rule 3 — a host that only ENDS in github.com, and github.com under another host"
# A suffix or a path component does not make a third-party host GitHub.
root=$(fixture reach-host-suffix)
cat > "$root/.github/workflows/host-suffix.yaml" <<'YAML'
name: Host suffix
on: [push]
jobs:
  suffix:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://notgithub.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
          curl -fsSL -O https://evil.example/github.com/other/thing/releases/download/v3.0.0/thing-3.0.0.tar.gz
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 3 — the API's release-asset endpoint"
# api.github.com serves the same bytes at /repos/<o>/<r>/releases/assets/<id>, measured on
# 2026-11-09: that address answered 302 to the asset under `Accept: application/octet-stream`.
# Its owner sits one path element later than github.com's, so it is read by a pattern of its own.
root=$(fixture reach-api-asset)
cat > "$root/.github/workflows/api-asset.yaml" <<'YAML'
name: API asset
on: [push]
jobs:
  api-asset:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -H "Accept: application/octet-stream" \
            -O https://api.github.com/repos/other/thing/releases/assets/183937293
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the repository the API endpoint's path carries" \
  "$(contains "$out" '^.github/workflows/api-asset.yaml:10: this file fetches a release asset of other/thing at https://api.github.com/repos/other/thing/releases/assets/183937293, and no row of .github/ci-tools.yaml names that URL')"

echo "case: rule 3 — a release asset of this repository's own"
# These bytes this repository publishes, and no job of it installs them, so the address is read
# and passed over. The name it is compared against is what repo-paths.sh answers, and that
# comparison is casefolded like every other comparison of a repository here: the second URL is
# this repository's own name in another case, which github.com reads as the same repository
# publishing the same bytes.
root=$(fixture reach-own-asset)
cat > "$root/.github/workflows/publish.yaml" <<'YAML'
name: Publish
on: [push]
jobs:
  publish:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v1.2.3/envoy-infra-linux-amd64.tar.gz
          curl -fsSL -O https://github.com/CyberMonkLabs/Legion/releases/download/envoy-infra-v1.2.3/envoy-infra-linux-amd64.tar.gz
YAML
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a no_second_source entry whose repository a row covers in another letter case"
# github.com reads an owner and a repository without regard to case, measured on 2026-11-09:
# the owner in another case, the repository in another case and both at once each answered 302
# with the asset, between two readings of the canonical address that answered 302. So
# Example/Tool is the tool row's repository, and an entry for it bypasses a tool that has a
# second source.
root=$(fixture decline-covered-repository-case)
cat > "$root/.github/workflows/tool.yaml" <<YAML
name: Tool
on: [push]
jobs:
  tool:
    runs-on: ubuntu-24.04
    steps:
      - shell: bash
        run: |
          curl -fsSL -O https://github.com/Example/Tool/releases/download/v2.0.0/tool_2.0.0_linux_amd64.tar.gz
          echo "$SOLO  tool_2.0.0_linux_amd64.tar.gz" | sha256sum -c -
YAML
cat >> "$root/.github/ci-tools.yaml" <<YAML

no_second_source:
  - url: https://github.com/Example/Tool/releases/download/v2.0.0/tool_2.0.0_linux_amd64.tar.gz
    digest: $SOLO
    pinned_in: .github/workflows/tool.yaml
    why: No registry outside this release serves these bytes today, and copying them into the ghcr package is the work dispatch://INFRA-1986 owns.
YAML
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the row that covers it, and the repository as the entry writes it" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the tool row's primary already covers Example/Tool, so this tool has a second source")"

summary "check-ci-tools.sh"
