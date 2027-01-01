#!/usr/bin/env bash
set -euo pipefail

results=$1
worker_drops=$2
shift 2
outside=("$@")

mapfile -t uses < "$results/root/uses"
mapfile -t worker_uses < "$results/worker/uses"
mapfile -t drops < "$worker_drops"
if ((${#worker_uses[@]} + ${#drops[@]} != ${#uses[@]})); then
  echo 'worker image workspace: a -dropuse flag did not remove a module from go.work' >&2
  exit 1
fi

status=0
check_sums() {
  local got=$results/$1/go.work.sum name=$2
  cmp -s -- go.work.sum "$got" && return
  status=1
  printf 'go.work.sum (%s): go mod download all added missing checksums or rewrote the file. Re-run the download and commit its changes.\n' "$name" >&2
  diff -u --label 'go.work.sum (committed)' --label "go.work.sum ($name after download)" -- go.work.sum "$got" >&2 || :
}
check_sums root 'root workspace'
check_sums worker 'worker image workspace'

for dir in "${uses[@]}"; do
  got=$results/modules/$dir
  if ! cmp -s -- "$got/tidy.diff" /dev/null; then
    cat -- "$got/tidy.diff" >&2
    printf '%s: GOWORK=off go mod tidy -diff failed; see Go output above\n' "$dir" >&2
    status=1
  fi
  if ! cmp -s -- "$dir/go.mod" "$got/go.mod"; then
    printf '%s/go.mod: go work sync changed this file. Run go work sync at the repository root and commit its changes.\n' "${dir#./}" >&2
    diff -u -- "$dir/go.mod" "$got/go.mod" >&2 || :
    status=1
  fi
done
for dir in "${outside[@]}"; do
  got=$results/modules/$dir
  if [[ ! -f "$got/tidy.diff" ]]; then
    printf '%s: the graph action kept no tidy result for this module; give @go_module_proxy_graph its module_files\n' "$dir" >&2
    status=1
  elif ! cmp -s -- "$got/tidy.diff" /dev/null; then
    cat -- "$got/tidy.diff" >&2
    printf '%s: GOWORK=off go mod tidy -diff failed; see Go output above\n' "$dir" >&2
    status=1
  fi
done
exit "$status"
