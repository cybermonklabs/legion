#!/usr/bin/env bash
set -euo pipefail

inventory=$1
shift
[[ $inventory == /* ]] || inventory=$TEST_SRCDIR/$inventory

under_testdata() {
  [[ /$1 == */testdata/* ]]
}

declare -A found=()
status=0
for path in "$@"; do
  # Bazel names a file of the root package ./go.mod.
  path=${path#./}
  found[$path]=1
  if [[ $path == go.mod ]] || under_testdata "$path"; then
    continue
  fi
  go mod edit -json "$path" |
    jq -r '.Replace // [] | .[] | select(.New.Version == null) | "replace \(.Old.Path) => \(.New.Path)"' \
      > "$TEST_TMPDIR/local-replaces"
  while IFS= read -r replace; do
    printf '%s: %s: a change in that directory can change what go mod tidy writes for this module, and no check runs tidy on a nested module. Put its packages in the root module.\n' "$path" "$replace" >&2
    status=1
  done < "$TEST_TMPDIR/local-replaces"
done
mapfile -d '' -t tracked < "$inventory"
if ((${#tracked[@]} == 0)); then
  echo 'check-go-nested-modules: the tracked go.mod inventory is empty' >&2
  status=1
fi
for path in "${tracked[@]}"; do
  if ! under_testdata "$path" && [[ -z ${found[$path]:-} ]]; then
    printf '%s: tracked go.mod is missing from the Bazel test inputs\n' "$path" >&2
    status=1
  fi
done
exit "$status"
