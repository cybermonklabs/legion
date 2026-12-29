#!/usr/bin/env bash
set -euo pipefail

declare -A place=()
status=0
while (($#)); do
  if [[ $1 == -- ]]; then
    shift
    break
  fi
  if [[ -n ${place[$1]:-} ]]; then
    printf '%s: listed twice in TIDY_MODULES_OUTSIDE_WORK\n' "$1" >&2
    status=1
  fi
  place[$1]=tidy
  shift
done

go work edit -json go.work | jq -ej '.Use[] | .DiskPath + "\u0000"' > "$TEST_TMPDIR/workspace-uses"
mapfile -d '' -t uses < "$TEST_TMPDIR/workspace-uses"
for dir in "${uses[@]}"; do
  dir=${dir#./}
  if [[ -n ${place[$dir]:-} ]]; then
    printf '%s: a module of go.work, also listed in TIDY_MODULES_OUTSIDE_WORK\n' "$dir" >&2
    status=1
  fi
  place[$dir]=go.work
done

declare -A found=()
in_work=0 tidy=0 untidy=0 testdata=0
for path in "$@"; do
  [[ $path == go.mod || $path == */go.mod ]] || continue
  if [[ /$path == */testdata/* ]]; then
    testdata=$((testdata + 1))
    continue
  fi
  dir=.
  [[ $path == go.mod ]] || dir=${path%/go.mod}
  found[$dir]=1
  if [[ ${place[$dir]:-} == go.work ]]; then
    in_work=$((in_work + 1))
    continue
  fi
  go mod edit -json "$path" |
    jq -r '.Replace // [] | .[] | select(.New.Version == null) | "replace \(.Old.Path)\(if .Old.Version then " " + .Old.Version else "" end) => \(.New.Path)"' \
      > "$TEST_TMPDIR/local-replaces"
  mapfile -t local_replaces < "$TEST_TMPDIR/local-replaces"
  if ((${#local_replaces[@]})); then
    tidy=$((tidy + 1))
    printf -v from '%s; ' "${local_replaces[@]}"
    printf '%s: held to tidy, from: %s\n' "$path" "${from%; }"
    if [[ ${place[$dir]:-} != tidy ]]; then
      printf '%s: replaces a module with a local directory, so its directory must be in TIDY_MODULES_OUTSIDE_WORK (bazel/go/tidy_modules.bzl), which //bazel/go:check_go_work_sum holds to GOWORK=off go mod tidy\n' "$path" >&2
      status=1
    fi
  else
    untidy=$((untidy + 1))
    printf '%s: not held to tidy, from: no replace with a local directory\n' "$path"
    if [[ ${place[$dir]:-} == tidy ]]; then
      printf '%s: its directory is in TIDY_MODULES_OUTSIDE_WORK, but it replaces no module with a local directory\n' "$path" >&2
      status=1
    fi
  fi
done
if ((${#found[@]} == 0)); then
  echo 'check-go-modules-listed: no go.mod outside a testdata directory was found, so nothing was compared' >&2
  exit 1
fi
for dir in "${!place[@]}"; do
  if [[ -z ${found[$dir]:-} ]]; then
    printf '%s: a module of %s, but the tree has no %s/go.mod\n' "$dir" "${place[$dir]/tidy/TIDY_MODULES_OUTSIDE_WORK}" "$dir" >&2
    status=1
  fi
done
printf 'go.mod files: %d in go.work, %d held to tidy, %d not held to tidy, %d under testdata\n' \
  "$in_work" "$tidy" "$untidy" "$testdata"
exit "$status"
