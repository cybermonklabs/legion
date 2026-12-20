#!/usr/bin/env bash
# Tests for the model tools installer, .github/actions/install-model-tools/install.sh, before it
# fetches anything: it refuses a host without curl and sha256sum, a host that is not Linux and a
# Quint release pairing that disagrees, and prints a failed pairing check's standard error; a
# pairing check that succeeds while it writes to standard error installs, and prints none of it.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# installer into it. The pairing cases also link the real fetch helper, .github/scripts/ci-tools.sh,
# and the log adapter it runs, beside a manifest of the Quint bundle's rows.
#
# NO CASE REACHES THE NETWORK: the pairing cases put a curl first on PATH that fails any call, and
# the last case's tools are installed before it runs, so no row is fetched.
#
# Run from anywhere: .github/scripts/check-ci-tools.test.sh
# CI runs it as the Bazel test //.github/scripts:check_ci_tools_test.
set -euo pipefail
# Every fixture is built inside `root=$(…)`, and bash does not carry errexit into a command
# substitution on its own: without this, a tree that failed to build is used anyway and the case
# reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
model_tools=.github/actions/install-model-tools
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The digests the rows pin. Made up: nothing fetches them, and the last case's install markers
# carry them.
QUINT=0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
QUINT_AARCH64=1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
EVALUATOR=2c3d4e5f607182932c3d4e5f607182932c3d4e5f607182932c3d4e5f60718293
EVALUATOR_AARCH64=3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
APALACHE=5f60718293a4b5c65f60718293a4b5c65f60718293a4b5c65f60718293a4b5c6
REGISTRY=ghcr.io/example/fixture/ci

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

# quint_fixture <name> [quint-evaluator version]: a tree whose manifest holds the Quint bundle's
# rows, Quint 0.35.0 paired with evaluator 0.8.0 and Apalache 0.62.4, the quint-evaluator row at
# the version given, beside the fetch helper and the log adapter it runs. Echoes the root.
quint_fixture() {
  local root="$work/$1" file
  mkdir -p "$root/.github/scripts"
  for file in ci-tools.sh ci-log-guard.sh ci-log-command.sh ci-log-command ci_log_command.py; do
    ln -s "$script_dir/$file" "$root/.github/scripts/$file"
  done
  printf 'registry: %s\n\ntools:\n' "$REGISTRY" > "$root/.github/ci-tools.yaml"
  quint_row "$root" quint 0.35.0 "$QUINT"
  printf '    pairing_read_from: 0.35.0\n    evaluator_version: 0.8.0\n    apalache_version: 0.62.4\n' >> "$root/.github/ci-tools.yaml"
  quint_row "$root" quint-aarch64 0.35.0 "$QUINT_AARCH64"
  printf '    pairing_read_from: 0.35.0\n    evaluator_version: 0.8.0\n    apalache_version: 0.62.4\n' >> "$root/.github/ci-tools.yaml"
  quint_row "$root" quint-evaluator "${2:-0.8.0}" "$EVALUATOR"
  quint_row "$root" quint-evaluator-aarch64 0.8.0 "$EVALUATOR_AARCH64"
  quint_row "$root" apalache 0.62.4 "$APALACHE"
  printf '%s\n' "$root"
}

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
root=$(quint_installer_fixture installer-pairing-mismatch 999.0.0)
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
printf '%s\n' "$QUINT" > "$quint_install/.ci-tools-quint"
printf '%s\n' "$QUINT_AARCH64" > "$quint_install/.ci-tools-quint-aarch64"
printf '%s\n' "$EVALUATOR" > "$evaluator_install/.ci-tools-quint-evaluator"
printf '%s\n' "$EVALUATOR_AARCH64" > "$evaluator_install/.ci-tools-quint-evaluator-aarch64"
run_installer "$root"
check "exits 0" "$(is "$status" 0)"
check "prints pinned Quint settings on stdout" "$(contains "$out" '^QUINT_VERSION=0\.35\.0$')"
check "the pairing helper emitted the warning" "$(is "$([[ -f $root/warned ]] && echo yes || echo no)" yes)"
check "does not print the pairing warning on stderr" "$(is "$([[ $err == *'pairing warning'* ]] && echo yes || echo no)" no)"

summary "install-model-tools/install.sh"
