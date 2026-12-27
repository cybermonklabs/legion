#!/usr/bin/env bash
set -euo pipefail
mode=$1
go=$(readlink -f "$2")
source=$3
proxy=$4
output=$PWD/$5
revision_input=$6
state=$7
main=$(readlink -f "$8")
adapter=$(readlink -f "$9")
if [ "$mode" = base ]; then
  read -r kind < "$state"
  case $kind in
    base) read -r revision < "$revision_input" ;;
    none | unset)
      mkdir -p "$output"
      printf '%s\n' "$kind" > "$output/state"
      printf '\n' > "$output/revision"
      exit 0
      ;;
    *) printf 'archive-fixture-driver: unknown base state %s\n' "$kind" >&2; exit 1 ;;
  esac
else
  revision=$revision_input
fi
case $mode in
  base|release) [[ $revision =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || { echo 'archive-fixture-driver: historical input requires its exact revision' >&2; exit 1; } ;;
  candidate) [ "$revision" = candidate ] || exit 2 ;;
  *) echo 'archive-fixture-driver: unknown source role' >&2; exit 2 ;;
esac
source=$(readlink -f "$source")
proxy=$(readlink -f "$proxy")
work=$(mktemp -d "$PWD/archive-fixture-driver.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/src" "$work/home" "$work/tmp" "$work/bin" "$output"
if [ "$mode" = candidate ]; then
  cp -RL -- "$source/." "$work/src/"
  chmod -R u+w -- "$work/src"
else
  tar -xf "$source" -C "$work/src"
fi
module=$work/src/packages/envoy
[ -f "$module/go.mod" ] && [ -f "$module/internal/dispatch/store/store.go" ] && [ -f "$module/internal/dispatch/pmdoc/display_tree_version.go" ] || { echo 'archive-fixture-driver: declared source lacks module/store/display-tree inputs' >&2; exit 1; }
(
  cd "$work/src"
  find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum
) > "$output/source-files.sha256"
if [ "$mode" = candidate ]; then
  sha256sum "$output/source-files.sha256" | cut -d ' ' -f1 > "$output/source.sha256"
else
  sha256sum "$source" | cut -d ' ' -f1 > "$output/source.sha256"
fi
mkdir -p "$module/cmd/archivefixture"
[ ! -e "$module/internal/dispatch/store/archivefixture.go" ] && [ ! -e "$module/cmd/archivefixture/main.go" ] || { echo 'archive-fixture-driver: source already occupies injected adapter paths' >&2; exit 1; }
cp "$main" "$module/cmd/archivefixture/main.go"
cp "$adapter" "$module/internal/dispatch/store/archivefixture.go"
ln -s "$go" "$work/bin/go"
export PATH="$work/bin:/usr/bin:/bin" HOME="$work/home" TMPDIR="$work/tmp"
export GOROOT="${go%/bin/go}" GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0 GOENV=off
export GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE=
export GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path" GOFLAGS=-modcacherw
(
  cd "$module"
  "$go" build -trimpath -buildvcs=false -o "$output/driver" ./cmd/archivefixture
)
printf '%s\n' "$revision" > "$output/revision"
printf '%s\n' "$mode" > "$output/role"
(
  printf '%s  driver-main-template\n' "$(sha256sum "$main" | cut -d ' ' -f1)"
  printf '%s  store-adapter-template\n' "$(sha256sum "$adapter" | cut -d ' ' -f1)"
  printf '%s  go-sdk\n' "$(sha256sum "$go" | cut -d ' ' -f1)"
  cd "$module"
  sha256sum go.mod go.sum
) > "$output/build-inputs.sha256"
