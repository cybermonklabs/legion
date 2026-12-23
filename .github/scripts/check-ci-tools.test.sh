#!/usr/bin/env bash
# Tests for the CI tool manifest checker and model tools installer.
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

# pins <root>: writes the pins the fixture rows answer to.
pins() {
  local root=$1
  printf '%s\n' 9.9.9 > "$root/.bun-version"
  cat > "$root/packages/daemon/docker/worker.Dockerfile" <<DOCKERFILE
# syntax=docker/dockerfile:1
ARG JJ_TOOL=github:example/jj@5.5.5

ARG UV_VERSION=6.6.6
ARG UV_SHA256=$UV_ARCHIVE
ARG BAZELISK_VERSION=1.0.0
ARG BAZELISK_SHA256=$TOOL
ARG BAZEL_VERSION=1.0.0
ARG BAZEL_SHA256=$TOOL
FROM scratch
DOCKERFILE
  cat > "$root/packages/envoy/infra/internal/pulumitest/pulumitest.go" <<GO
package pulumitest

// DockerPluginVersion is the plugin version the live programs pin.
const DockerPluginVersion = "4.4.4"
GO
}

# fixture <name> [<base-tool>]: a green tree with five rows, the pins they agree with,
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

# platform_row <root> <name> <version> <asset-platform>: appends a platform build.
# Both URLs hold the version so rule 1 accepts them independently of the base row.
platform_row() {
  local platform=$4
  cat >> "$1/.github/ci-tools.yaml" <<YAML

  - name: $2
    version: $3
    digest: $SOLO
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: https://github.com/example/tool/releases/download/v$3/tool_$3_$platform.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/tool/releases/download/v$3/tool_$3_$platform.tar.gz
    mirror_member: ""
YAML
}

for arch in amd64 arm64; do
  echo "case: rule 2 — a macOS $arch row at the base version"
  root=$(fixture "pin-darwin-$arch-agrees" gotestsum)
  platform_row "$root" "gotestsum-darwin-$arch" 1.0.0 "darwin_$arch"
  run_gate "$root"
  check "exits 0" "$(is "$status" 0)"

  echo "case: rule 2 — a macOS $arch row at a different version"
  root=$(fixture "pin-darwin-$arch-version" gotestsum)
  platform_row "$root" "gotestsum-darwin-$arch" 2.0.0 "darwin_$arch"
  run_gate "$root"
  check "fails" "$(is "$status" 1)"
  check "names both rows and both versions" \
    "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the gotestsum-darwin-$arch row's version is 2.0.0 and the gotestsum row's is 1.0.0.")"

  echo "case: rule 2 — a macOS $arch row without a base row"
  root=$(fixture "pin-darwin-$arch-orphan")
  platform_row "$root" "orphan-darwin-$arch" 1.0.0 "darwin_$arch"
  run_gate "$root"
  check "fails" "$(is "$status" 1)"
  check "names the row and the base row it lacks" \
    "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the orphan-darwin-$arch row is a platform variant of the orphan row, which this file does not hold.")"
done

GH=8293a4b5c6d7e8f90718293a4b5c6d7e8f90718293a4b5c6d7e8f90718293a4b
GH_ARCHIVE=93a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f607182

# gh_row <root> <version>: appends a gh row at that version in the shape of the manifest's own,
# its binary taken out of the release tarball, whose digest is $GH_ARCHIVE.
gh_row() {
  cat >> "$1/.github/ci-tools.yaml" <<YAML

  - name: gh
    version: $2
    digest: $GH
    digest_of: the binary inside the release tarball
    primary_source: github-release
    primary: https://github.com/example/gh/releases/download/v$2/gh_$2_linux_amd64.tar.gz
    primary_digest: $GH_ARCHIVE
    primary_digest_of: the release tarball, whole
    primary_member: gh_$2_linux_amd64/bin/gh
    second_source: ghcr-mirror
    max_time: 60
    mirror_from: https://github.com/example/gh/releases/download/v$2/gh_$2_linux_amd64.tar.gz
    mirror_member: gh_$2_linux_amd64/bin/gh
YAML
}

# gh_pins <root> <ARG GH_TOOL> <ARG GH_SHA256>: adds the two gh ARGs to the fixture's Dockerfile,
# an empty one written as a bare `ARG <name>`, which declares the argument with no value.
gh_pins() {
  local tool=${2:+=$2} sha=${3:+=$3}
  printf 'ARG GH_TOOL%s\nARG GH_SHA256%s\n' "$tool" "$sha" >> "$1/packages/daemon/docker/worker.Dockerfile"
}

echo "case: rule 2 — the gh row agrees with ARG GH_TOOL and ARG GH_SHA256"
root=$(fixture pin-gh-agrees)
gh_row "$root" 7.7.7
gh_pins "$root" gh@7.7.7 "$GH_ARCHIVE"
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: rule 2 — the gh row and ARG GH_TOOL disagree"
root=$(fixture pin-gh-version)
gh_row "$root" 7.7.7
gh_pins "$root" gh@7.7.8 "$GH_ARCHIVE"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both values and both files" \
  "$(contains "$out" "^.github/ci-tools.yaml:[0-9]*: the gh row's version is 7.7.7 and packages/daemon/docker/worker.Dockerfile pins ARG GH_TOOL=gh@7.7.8, whose version is 7.7.8.")"
check "and says which of the two to move" \
  "$(contains "$out" 'move this row to the ARG.s version, or the ARG to the row.s.')"

echo "case: rule 2 — the gh row's primary_digest and ARG GH_SHA256 disagree"
# The row's own `digest` is of the binary inside the tarball, so the literal that answers to the
# ARG is `primary_digest`: both are the digest of the release tarball the binary comes out of.
root=$(fixture pin-gh-digest)
gh_row "$root" 7.7.7
gh_pins "$root" gh@7.7.7 "$GH"
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names both digests and both files" \
  "$(contains "$out" "the gh row's primary_digest is $GH_ARCHIVE and packages/daemon/docker/worker.Dockerfile pins ARG GH_SHA256=$GH")"
check "and says one admits what the other refuses" \
  "$(contains "$out" 'one of the two admits bytes the other refuses')"

echo "case: rule 2 — a gh row, and a Dockerfile that gives ARG GH_TOOL and ARG GH_SHA256 no value"
root=$(fixture pin-gh-missing)
gh_row "$root" 7.7.7
gh_pins "$root" "" ""
run_gate "$root"
check "fails" "$(is "$status" 1)"
check "names the ARG GH_TOOL it lacks" \
  "$(contains "$out" "^packages/daemon/docker/worker.Dockerfile:1: this file declares no ARG GH_TOOL=<value>, and the gh row of .github/ci-tools.yaml carries what it pins")"
check "and the ARG GH_SHA256" \
  "$(contains "$out" "this file declares no ARG GH_SHA256=<value>")"

echo "case: rule 2 — no gh row, and a Dockerfile with no gh ARG"
# Every other fixture: the gh ARGs are read only where a gh row exists.
root=$(fixture pin-gh-absent)
run_gate "$root"
check "exits 0" "$(is "$status" 0)"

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
  local root
  root=$(fixture "$1")
  ln -s "$script_dir/ci-tools.sh" "$root/.github/scripts/ci-tools.sh"
  quint_row "$root" quint "${5-0.35.0}" "$TOOL"
  printf '    pairing_read_from: 0.35.0\n    evaluator_version: 0.8.0\n    apalache_version: %s\n' "${4-0.62.4}" >> "$root/.github/ci-tools.yaml"
  quint_row "$root" quint-aarch64 "${2:-0.35.0}" "$QUINT_AARCH64"
  printf '    pairing_read_from: 0.35.0\n    evaluator_version: 0.8.0\n    apalache_version: 0.62.4\n' >> "$root/.github/ci-tools.yaml"
  quint_row "$root" quint-evaluator "${3:-0.8.0}" "$JJ"
  quint_row "$root" quint-evaluator-aarch64 0.8.0 "$BUN"
  quint_row "$root" apalache 0.62.4 "$SOLO"
  printf '%s\n' "$root"
}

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

summary "check-ci-tools.sh and install-model-tools/install.sh"
