#!/usr/bin/env bash
set -euo pipefail

declare -A place=()
status=0
kind=
while (($#)); do
  case $1 in
    --checked | --unchecked) kind=${1#--} ;;
    --)
      shift
      break
      ;;
    *)
      if [[ -z $kind ]]; then
        printf 'check-go-modules-listed: %s comes before --checked or --unchecked\n' "$1" >&2
        exit 2
      fi
      if [[ -n ${place[$1]:-} ]]; then
        printf '%s: listed as %s and as %s\n' "$1" "${place[$1]}" "$kind" >&2
        status=1
      fi
      place[$1]=$kind
      ;;
  esac
  shift
done

go work edit -json go.work | jq -ej '.Use[] | .DiskPath + "\u0000"' > "$TEST_TMPDIR/workspace-uses"
mapfile -d '' -t uses < "$TEST_TMPDIR/workspace-uses"
for dir in "${uses[@]}"; do
  dir=${dir#./}
  if [[ -n ${place[$dir]:-} ]]; then
    printf '%s: a module of go.work, also listed as %s\n' "$dir" "${place[$dir]}" >&2
    status=1
  fi
  place[$dir]=go.work
done

declare -A found=()
in_work=0 checked=0 unchecked=0 testdata=0
for path in "$@"; do
  [[ $path == go.mod || $path == */go.mod ]] || continue
  if [[ /$path == */testdata/* ]]; then
    testdata=$((testdata + 1))
    continue
  fi
  dir=.
  [[ $path == go.mod ]] || dir=${path%/go.mod}
  found[$dir]=1
  listed=${place[$dir]:-}
  if [[ $listed == go.work ]]; then
    in_work=$((in_work + 1))
    continue
  fi
  local_replaces=$(go mod edit -json "$path" | jq '[.Replace // [] | .[] | select(.New.Version == null)] | length')
  if ((local_replaces > 0)); then
    class=checked
    why="its go.mod replaces $local_replaces module(s) with a local directory, so it belongs in _TIDY_MODULES_OUTSIDE_WORK (bazel/go/BUILD.bazel), which //bazel/go:check_go_work_sum holds to GOWORK=off go mod tidy"
  else
    class=unchecked
    why="its go.mod replaces no module with a local directory, so it belongs in the --unchecked arguments of //bazel/go:check_go_modules_listed"
  fi
  if [[ -z $listed ]]; then
    printf '%s: a module outside go.work that no list names; %s\n' "$path" "$why" >&2
    status=1
    continue
  fi
  if [[ $listed != "$class" ]]; then
    printf '%s: listed as %s; %s\n' "$path" "$listed" "$why" >&2
    status=1
  fi
  case $listed in
    checked) checked=$((checked + 1)) ;;
    unchecked) unchecked=$((unchecked + 1)) ;;
  esac
done
if ((${#found[@]} == 0)); then
  echo 'check-go-modules-listed: no go.mod outside a testdata directory was found, so nothing was compared' >&2
  exit 1
fi
for dir in "${!place[@]}"; do
  if [[ -z ${found[$dir]:-} ]]; then
    printf '%s: listed as %s, but the tree has no %s/go.mod\n' "$dir" "${place[$dir]}" "$dir" >&2
    status=1
  fi
done
printf 'go.mod files: %d in go.work, %d checked, %d unchecked, %d under testdata\n' \
  "$in_work" "$checked" "$unchecked" "$testdata"
exit "$status"
