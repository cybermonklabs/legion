#!/usr/bin/env bash
set -euo pipefail

mode=${1:?usage: references_oracle_build.sh <source|base|names> <inputs...>}
shift
root=$PWD
work=$(mktemp -d)
trap 'chmod -R u+w -- "$work"; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp"
export HOME="$work/home" TMPDIR="$work/tmp" PATH=/usr/bin:/bin LC_ALL=C
export GOENV=off GOTOOLCHAIN=local GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE=
export GOCACHE="$work/cache" GOMODCACHE="$work/modcache" GOPATH="$work/gopath" CGO_ENABLED=0

case "$mode" in
source)
  git="$root/$1" go=$(readlink -f "$2") downloader="$root/$3" pinned="$root/$4"
  revision=$5 archive="$root/$6" proxy="$root/$7" receipt="$root/$8"
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 GIT_NO_REPLACE_OBJECTS=1
  export GOROOT="${go%/bin/go}"
  "$git" init -q --bare --template= "$work/repo"
  "$git" -C "$work/repo" fetch --depth=1 https://github.com/cybermonklabs/legion.git "$revision"
  actual=$("$git" -C "$work/repo" rev-parse FETCH_HEAD)
  if [[ "$actual" != "$revision" ]]; then
    printf 'Historical source resolved to %s, expected %s.\n' "$actual" "$revision" >&2
    exit 1
  fi
  "$git" -C "$work/repo" -c tar.umask=0002 archive --format=tar "$revision" > "$archive"
  mkdir "$work/source"
  tar -xf "$archive" -C "$work/source"
  bash "$downloader" "$go" "$pinned" "$work/source" "$proxy" references_oracle_source released
  printf 'revision %s\n' "$revision" > "$receipt"
  sha256sum "$archive" >> "$receipt"
  ;;
base)
  go=$(readlink -f "$1") archive="$root/$2" proxy="$root/$3" source_receipt="$root/$4"
  driver="$root/$5" compatibility="$root/$6" output="$root/$7"
  mkdir -p "$work/source" "$output"
  tar -xf "$archive" -C "$work/source"
  cd "$work/source"
  production() {
    find packages/envoy -type f ! -name '*_test.go' -print0 | LC_ALL=C sort -z | xargs -0 sha256sum
  }
  production > "$work/production.before"
  bash "$compatibility" "$work/source"
  cp "$driver" packages/envoy/internal/dispatch/api/references_disclosure_oracle_test.go
  production > "$work/production.after"
  cmp "$work/production.before" "$work/production.after"
  export GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOFLAGS='-modcacherw -p=3'
  (cd packages/envoy && "$go" test -c -vet=off -trimpath -tags testhooks,referenceoracle -o "$output/api.test" ./internal/dispatch/api/)
  cat "$source_receipt" > "$output/provenance.txt"
  compatibility_digest=$(sha256sum "$compatibility")
  driver_digest=$(sha256sum "$driver")
  production_digest=$(sha256sum "$work/production.after")
  printf 'compatibility %s\ndriver %s\nproduction %s\n' "${compatibility_digest%% *}" "${driver_digest%% *}" "${production_digest%% *}" >> "$output/provenance.txt"
  "$go" version >> "$output/provenance.txt"
  digest=$(sha256sum "$output/api.test")
  digest=${digest%% *}
  printf 'executable %s\n' "$digest" >> "$output/provenance.txt"
  ;;
names)
  go=$(readlink -f "$1") tree="$root/$2" proxy="$root/$3" probe="$root/$4"
  test="$root/$5" mutation=${6:+$root/$6} output="$root/$7"
  mkdir -p "$work/source" "$output"
  cp -RL "$tree/." "$work/source/"
  chmod -R u+w "$work/source"
  patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1 -d "$work/source" < "$probe"
  cp "$test" "$work/source/packages/envoy/internal/dispatch/api/references_name_probe_test.go"
  if [[ -n "$mutation" ]]; then
    patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1 -d "$work/source" < "$mutation"
  fi
  export GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOFLAGS='-modcacherw -p=3'
  (cd "$work/source/packages/envoy" && "$go" test -c -vet=off -trimpath -tags testhooks -o "$output/api.test" ./internal/dispatch/api/)
  sha256sum "$probe" "$test" ${mutation:+"$mutation"} "$output/api.test" > "$output/provenance.txt"
  ;;
*)
  printf 'Unknown oracle build mode: %s\n' "$mode" >&2
  exit 2
  ;;
esac
