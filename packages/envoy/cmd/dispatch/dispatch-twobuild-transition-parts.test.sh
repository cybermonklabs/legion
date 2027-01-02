#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: dispatch-twobuild-transition-parts.test.sh --sources <file>... --cases <test>..." >&2
  exit 2
}

sources=()
cases=()
holder=
while (($# > 0)); do
  case "$1" in
    --sources) holder=sources ;;
    --cases) holder=cases ;;
    -*) usage ;;
    *)
      [[ -n "$holder" ]] || usage
      if [[ "$holder" == sources ]]; then sources+=("$1"); else cases+=("$1"); fi
      ;;
  esac
  shift
done
((${#sources[@]} > 0 && ${#cases[@]} > 0)) || usage

declared_in() {
  local file
  for file in "$@"; do
    [[ -f "$file" ]] || {
      echo "the transition source $file is no file of this package" >&2
      return 1
    }
    sed -n 's/^func \(Test[A-Za-z0-9_]*\)(t \*testing\.T) {$/\1/p' "$file"
  done
}

body_of() {
  sed -n "/^func $2(t \*testing\.T) {\$/,/^}\$/p" "$1"
}

check_parts() {
  local name failed=0
  local -A found=() parts=()
  while read -r name; do found["$name"]=1; done < <(declared_in "${sources[@]}")
  ((${#found[@]} > 0)) || {
    echo "the transition sources declare no test, so this check read nothing" >&2
    return 1
  }
  for name in "$@"; do
    if [[ -n "${parts[$name]:-}" ]]; then
      echo "duplicate transition part: $name" >&2
      failed=1
    fi
    parts["$name"]=1
    if [[ -z "${found[$name]:-}" ]]; then
      echo "transition part declares no test of the transition sources: $name" >&2
      failed=1
    fi
  done
  for name in "${!found[@]}"; do
    if [[ -z "${parts[$name]:-}" ]]; then
      echo "a test of the transition sources has no transition part: $name" >&2
      failed=1
    fi
  done
  return "$failed"
}

check_contract() {
  local name file found failed=0
  for name in "$@"; do
    found=
    for file in "${sources[@]}"; do
      case "$(body_of "$file" "$name")" in
        *'contract.Ran(t)'*) found=1 ;;
      esac
    done
    if [[ -z "$found" ]]; then
      echo "the transition case $name calls no contract.Ran(t), so a run that skipped it would read as a run that passed" >&2
      failed=1
    fi
  done
  return "$failed"
}

work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/transition-parts.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

check_parts "${cases[@]}"
echo "PASS: every test of the transition sources has exactly one part (${#cases[@]} tests)"
check_contract "${cases[@]}"
echo "PASS: every transition case calls contract.Ran(t)"

if check_parts "${cases[@]:1}" > "$work/dropped.out" 2>&1; then
  echo 'a dropped transition case was accepted' >&2
  exit 1
fi
grep -qF "a test of the transition sources has no transition part: ${cases[0]}" "$work/dropped.out"
echo "PASS: dropping ${cases[0]} fails and names it"

mkdir -p "$work/planted"
for file in "${sources[@]}"; do
  grep -vF 'contract.Ran(t)' "$file" > "$work/planted/${file##*/}"
done
if (sources=("$work/planted/"*) && check_contract "${cases[@]}") > "$work/silent.out" 2>&1; then
  echo 'a transition case with no contract.Ran(t) was accepted' >&2
  exit 1
fi
grep -qF "the transition case ${cases[0]} calls no contract.Ran(t)" "$work/silent.out"
echo "PASS: a case with no contract.Ran(t) fails and names it"
