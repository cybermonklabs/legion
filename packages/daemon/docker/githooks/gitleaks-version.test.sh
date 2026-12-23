#!/usr/bin/env bash
# Four files name the gitleaks the private-name pre-push hook runs, and they must name one version.
# packages/daemon/go.mod requires the module the worker image builds its gitleaks from, and the
# image stamps that version into the binary (worker.Dockerfile's go stage). The image build then
# refuses a gitleaks that prints another version than the one its probe step names. The hook
# accepts one version alone (gitleaks_version=). patches/gitleaks-version.patch stamps a version
# into the gitleaks Bazel builds for //packages/daemon:private_names_test, since the binary Gazelle
# writes prints none. A go.mod bump without the patch would let that test pass a gitleaks the image
# build refuses at release, so this check fails until all four agree.
#
# Each run also checks a copy of the four files with one version changed, which must fail.
#
# Run from anywhere: bash packages/daemon/docker/githooks/gitleaks-version.test.sh
# CI runs it as //packages/daemon:gitleaks_version_test.
set -euo pipefail

root=$(cd -- "$(dirname -- "$0")/../../../.." && pwd -P)
files=(
  packages/daemon/go.mod
  patches/gitleaks-version.patch
  packages/daemon/docker/githooks/private-names
  packages/daemon/docker/worker.Dockerfile
)
patterns=(
  '^[[:space:]]*(require[[:space:]]+)?github\.com/zricethezav/gitleaks/v8[[:space:]]+v([^[:space:]]+)([[:space:]]*//.*)?$'
  '^\+[[:space:]]*x_defs = \{"github\.com/zricethezav/gitleaks/v8/version\.Version": "([^"]+)"\},$'
  '^gitleaks_version=([^[:space:]]+)$'
  'test "\$gitleaks_version" = ([^;[:space:]]+);'
)
# The capture group that holds each pattern's version.
groups=(2 1 1 1)

# version_of <tree> <index>: the one version file <index> of <tree> names, or a refusal.
version_of() {
  local file=$1/${files[$2]} lines
  lines=$(grep -E -- "${patterns[$2]}" "$file") || {
    echo "${files[$2]} names no gitleaks version" >&2
    return 1
  }
  if [[ $lines == *$'\n'* ]]; then
    echo "${files[$2]} names a gitleaks version more than once" >&2
    return 1
  fi
  [[ $lines =~ ${patterns[$2]} ]] || return 1
  printf '%s\n' "${BASH_REMATCH[${groups[$2]}]}"
}

# agree <tree>: prints each version of <tree>'s four files; status 0 when they name one version,
# 1 when they name more than one, and 2 when a file names none or names one more than once.
agree() {
  local i first='' version status=0
  for i in "${!files[@]}"; do
    version=$(version_of "$1" "$i") || return 2
    printf '  %s: %s\n' "${files[$i]}" "$version"
    if [[ -z $first ]]; then
      first=$version
    elif [[ $version != "$first" ]]; then
      status=1
    fi
  done
  return "$status"
}

# disagrees <tree>: whether <tree>'s files all name a version, and more than one.
disagrees() {
  local status=0
  agree "$1" > /dev/null || status=$?
  ((status == 1))
}

echo 'gitleaks versions:'
if ! agree "$root"; then
  echo 'FAIL: the files above must name one gitleaks version' >&2
  exit 1
fi

copy=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/gitleaks-version.XXXXXX")
trap 'rm -rf -- "$copy"' EXIT
for i in "${!files[@]}"; do
  mkdir -p "$copy/$(dirname -- "${files[$i]}")"
  cp -- "$root/${files[$i]}" "$copy/${files[$i]}"
done
sed -E -i 's#(gitleaks/v8[[:space:]]+v)[^[:space:]]+#\10.0.0-control#' "$copy/packages/daemon/go.mod"
disagrees "$copy" || {
  echo 'FAIL: a go.mod that requires another gitleaks did not disagree with the other files' >&2
  exit 1
}
cp -- "$root/packages/daemon/go.mod" "$copy/packages/daemon/go.mod"
sed -E -i 's#(version\.Version": ")[^"]+#\10.0.0-control#' "$copy/patches/gitleaks-version.patch"
disagrees "$copy" || {
  echo 'FAIL: a patch that stamps another version did not disagree with the other files' >&2
  exit 1
}
echo 'PASS: every gitleaks pin names one version, and a copy with one changed fails'
