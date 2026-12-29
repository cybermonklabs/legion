#!/usr/bin/env bash
set -euo pipefail

skeleton=$1
worker_drops=$2
shift 2
outside=("$@")

cache=${LEGION_GO_PROXY:?the graph tool declares the module cache}
if ! marker=$(readlink -e "$cache/legion-module-cache"); then
  printf 'check-go-work-sum: no module cache marker in %s\n' "$cache" >&2
  exit 2
fi
cache=${marker%/*}
modcache=${GOMODCACHE:?the tool wrapper provides a private module cache}
mkdir -p "$modcache/cache/download"
if [ -d "$cache/cache/download" ]; then
  cp -rs -- "$cache/cache/download/." "$modcache/cache/download/"
  chmod -R u+w -- "$modcache/cache/download"
  (cd "$cache/cache/download" && find . -type f ! -name '*.zip' -print0 |
    xargs -0 -r cp --remove-destination --parents -t "$modcache/cache/download")
fi
find "$cache" -mindepth 1 \( -path "$cache/cache" -prune -o -type d -name '*@v*' -print0 -prune \) \
  > "$TEST_TMPDIR/cached-module-dirs"
while IFS= read -r -d '' dir; do
  destination=$modcache/${dir#"$cache/"}
  mkdir -p -- "${destination%/*}"
  ln -sT -- "$dir" "$destination"
done < "$TEST_TMPDIR/cached-module-dirs"
export GOPROXY=off

root=$TEST_TMPDIR/workspace
worker=$TEST_TMPDIR/worker-workspace
mkdir -p "$root" "$worker"

cp -R -- "$skeleton/." "$root/"
chmod -R u+w -- "$root"
install -m 0644 -- go.work go.work.sum "$root/"
go work edit -json go.work | jq -ej '.Use[] | .DiskPath + "\u0000"' > "$TEST_TMPDIR/workspace-uses"
mapfile -d '' -t uses < "$TEST_TMPDIR/workspace-uses"
for dir in "${uses[@]}"; do
  if [[ "$dir" = /* || "/$dir/" = */../* ]]; then
    printf 'go.work: use path must stay inside the workspace: %s\n' "$dir" >&2
    exit 1
  fi
  mkdir -p "$root/$dir"
  install -m 0644 -- "$dir/go.mod" "$root/$dir/"
  if [[ -f "$dir/go.sum" ]]; then
    install -m 0644 -- "$dir/go.sum" "$root/$dir/"
  fi
done
for dir in "${outside[@]}"; do
  mkdir -p "$root/$dir"
  install -m 0644 -- "$dir/go.mod" "$dir/go.sum" "$root/$dir/"
done

install -m 0644 -- go.work go.work.sum "$worker/"
mapfile -t drops < "$worker_drops"
go work edit "${drops[@]}" "$worker/go.work"
go work edit -json "$worker/go.work" | jq -ej '.Use[] | .DiskPath + "\u0000"' > "$TEST_TMPDIR/worker-uses"
mapfile -d '' -t worker_uses < "$TEST_TMPDIR/worker-uses"
if ((${#worker_uses[@]} + ${#drops[@]} != ${#uses[@]})); then
  echo 'worker image workspace: a -dropuse flag did not remove a module from go.work' >&2
  exit 1
fi
for dir in "${worker_uses[@]}"; do
  mkdir -p "$worker/$dir"
  install -m 0644 -- "$dir/go.mod" "$worker/$dir/"
  if [[ -f "$dir/go.sum" ]]; then
    install -m 0644 -- "$dir/go.sum" "$worker/$dir/"
  fi
done

check_download() {
  local dir=$1 name=$2
  if ! (cd "$dir" && go mod download all); then
    printf 'go.work.sum (%s): go mod download all could not finish with the declared module cache\n' "$name" >&2
    return 1
  fi
  if ! cmp -s -- go.work.sum "$dir/go.work.sum"; then
    printf 'go.work.sum (%s): go mod download all added missing checksums or rewrote the file. Re-run the download and commit its changes.\n' "$name" >&2
    diff -u --label 'go.work.sum (committed)' --label "go.work.sum ($name after download)" -- go.work.sum "$dir/go.work.sum" >&2 || :
    return 1
  fi
}

status=0
check_download "$root" 'root workspace' || status=1
check_download "$worker" 'worker image workspace' || status=1
for dir in "${uses[@]}" "${outside[@]}"; do
  [[ -f "$dir/go.sum" ]] || continue
  if ! (cd "$root/$dir" && GOWORK=off go mod tidy -diff); then
    printf '%s: GOWORK=off go mod tidy -diff failed; see Go output above\n' "$dir" >&2
    status=1
  fi
done
if ! (cd "$root" && go work sync); then
  echo 'go.work: go work sync could not finish with the declared module cache' >&2
  exit 1
fi
for dir in "${uses[@]}"; do
  if ! cmp -s -- "$dir/go.mod" "$root/$dir/go.mod"; then
    printf '%s/go.mod: go work sync changed this file. Run go work sync at the repository root and commit its changes.\n' "${dir#./}" >&2
    diff -u -- "$dir/go.mod" "$root/$dir/go.mod" >&2 || :
    status=1
  fi
done
exit "$status"
