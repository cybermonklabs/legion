#!/usr/bin/env bash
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
groups=(2 1 1 1)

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
